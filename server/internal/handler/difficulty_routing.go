package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/runpreset"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// recordDifficultyRouting observes only: it never modifies the launch response.
// A retry inherits context, so the immutable key is scoped to this task ID.
func (h *Handler) recordDifficultyRouting(ctx context.Context, task *db.AgentTaskQueue, issue db.Issue, agent db.Agent, runtime db.AgentRuntime, resp *AgentTaskResponse) error {
	if resp.Agent == nil {
		return nil
	}
	var previous struct {
		Routing struct {
			Run string `json:"run"`
		} `json:"difficulty_routing"`
	}
	_ = json.Unmarshal(task.Context, &previous)
	id := uuidToString(task.ID)
	if previous.Routing.Run == id {
		return nil
	}
	ws, err := h.Queries.GetWorkspace(ctx, issue.WorkspaceID)
	if err != nil {
		return err
	}
	var settings struct {
		Policies map[string]json.RawMessage `json:"run_presets"`
	}
	_ = json.Unmarshal(ws.Settings, &settings)
	var pin runpreset.Tier
	if task.WorkflowStep.Valid {
		def, _, e := issueworkflow.ForProject(ctx, h.Queries, issue.WorkspaceID, issue.ProjectID)
		if e != nil {
			return e
		}
		if def != nil {
			step, _ := def.Step(task.WorkflowStep.String)
			pin = runpreset.Tier(step.Preset)
		}
	}
	failed := false
	parent := task.RetryOfTaskID
	if !parent.Valid {
		parent = task.RerunOfTaskID
	}
	if parent.Valid {
		p, e := h.Queries.GetAgentTask(ctx, parent)
		if e != nil {
			return e
		}
		// Infrastructure retries do not establish a model-quality failure.
		failed = p.Status == "failed" && (p.FailureReason.String == string(taskfailure.ReasonAgentProcessFailure) || p.FailureReason.String == string(taskfailure.ReasonAgentEmptyOrUnparseableOutput))
	}
	work, rule := runpreset.Difficulty(issue.Title, "", pin, failed)
	actual := runpreset.Candidate{Runtime: uuidToString(runtime.ID), Lab: agentreview.LabForModel(resp.Agent.Model), Model: resp.Agent.Model}
	if actual.Lab == "" {
		actual.Lab = agentreview.LabForProvider(runtime.Provider)
	}
	proposed, reason := actual, "runtime_order"
	// The connector currently has no account-to-runtime identity binding. A
	// platform total cannot prove the quota of any particular runtime account.
	// Keep today's order until that binding exists; never invent one from lab.
	if work == runpreset.Protected {
		reason = "quota_account_binding_missing"
	}
	resumed := (resp.PriorSessionID != "" || task.SessionID.Valid && task.SessionID.String != "") && !task.ForceFreshSession
	if resumed {
		reason = "session_affinity"
	} else if raw, ok := settings.Policies[uuidToString(agent.ID)]; ok {
		d, e := runpreset.DecodeDocument(raw)
		var models []ModelEntry
		if c, _ := h.currentModelCatalog(ctx, uuidToString(runtime.ID), runtime.Provider); c != nil {
			models = c.Models
		}
		if e == nil {
			b, bindErr := runpreset.BindWork(d, uuidToString(agent.WorkspaceID), uuidToString(agent.ID), actual.Runtime, work, nil, false, catalogSupports(models))
			if bindErr == nil && sameLabTier(agent.Model.String, runtime.Provider, b.Option.Model) {
				proposed.Model = b.Option.Model
			} else if bindErr != nil {
				reason = bindErr.Error()
			}
		} else {
			reason = "preset_invalid"
		}
	} else {
		reason = "preset_not_configured"
	}
	difficulty := map[runpreset.Work]string{runpreset.Routine: "easy", runpreset.Standard: "medium", runpreset.Protected: "hard"}[work]
	log := map[string]any{"run": id, "difficulty": difficulty, "rule": rule, "reason": reason, "actual_model": actual.Model, "actual_lab": actual.Lab, "proposed_model": proposed.Model, "proposed_lab": proposed.Lab, "applied": false, "usd_difference": nil, "usd_reason": "token_and_price_evidence_missing", "observed_at": time.Now().UTC(), "quota_reason": "account_binding_missing", "quota": []map[string]any{}}
	if work == runpreset.Protected && h.ConnectedApps != nil {
		bounded, cancel := context.WithTimeout(ctx, time.Second)
		workspace, rows, ok, readErr := h.ConnectedApps.AccountQuota(bounded)
		cancel()
		if ok && readErr == nil && workspace == issue.WorkspaceID {
			evidence := []map[string]any{}
			for _, row := range rows {
				e := map[string]any{}
				for _, key := range []string{"account_id", "platform", "window", "used_percent", "observed_at", "resets_at", "traffic_unavailable"} {
					e[key] = row[key]
				}
				evidence = append(evidence, e)
			}
			log["quota"] = evidence
		} else {
			log["quota_reason"] = "reading_unavailable"
		}
	}
	if actual.Model == proposed.Model {
		log["usd_difference"], log["usd_reason"] = 0, "same_model"
	}
	raw, err := json.Marshal(log)
	if err != nil {
		return err
	}
	_, err = h.DB.Exec(ctx, `UPDATE agent_task_queue SET context=jsonb_set(COALESCE(context,'{}'::jsonb),'{difficulty_routing}',$2::jsonb) WHERE id=$1 AND agent_id=$3 AND runtime_id=$5 AND dispatched_at=$6 AND status='dispatched' AND (context->'difficulty_routing'->>'run' IS DISTINCT FROM $4)`, task.ID, raw, agent.ID, id, task.RuntimeID, task.DispatchedAt)
	if err != nil {
		return fmt.Errorf("record difficulty routing: %w", err)
	}
	return nil
}
