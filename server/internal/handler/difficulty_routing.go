package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/metrics"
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
		failed = rerunSourceMatchesTaskScope(*task, p) && p.Status == "failed" && (p.FailureReason.String == string(taskfailure.ReasonAgentProcessFailure) || p.FailureReason.String == string(taskfailure.ReasonAgentEmptyOrUnparseableOutput))
	}
	request := []string{issue.Description.String, resp.TriggerCommentContent, resp.HandoffNote}
	for _, comment := range resp.CoalescedComments {
		request = append(request, comment.Content)
	}
	work, rule := runpreset.Difficulty(issue.Title, "", pin, failed, request...)
	actual := struct{ Runtime, Lab, Model string }{Runtime: uuidToString(runtime.ID), Lab: agentreview.LabForModel(resp.Agent.Model), Model: resp.Agent.Model}
	if actual.Lab == "" {
		actual.Lab = agentreview.LabForProvider(runtime.Provider)
	}
	proposed, reason := actual, "preset_not_configured"
	var tier runpreset.Tier
	var family string
	resumed := (resp.PriorSessionID != "" || task.SessionID.Valid && task.SessionID.String != "") && !task.ForceFreshSession
	var models []ModelEntry
	if c, _ := h.currentModelCatalog(ctx, actual.Runtime, runtime.Provider); c != nil {
		models = c.Models
	}
	if raw, ok := settings.Policies[uuidToString(agent.ID)]; ok {
		d, e := runpreset.DecodeDocument(raw)
		if e != nil {
			reason = "preset_invalid"
		} else if b, e := runpreset.BindWork(d, uuidToString(agent.WorkspaceID), uuidToString(agent.ID), actual.Runtime, work, nil, false, catalogSupports(models)); e != nil {
			reason = e.Error()
		} else if sameLabTier(agent.Model.String, runtime.Provider, b.Option.Model) {
			proposed.Model, tier, reason = b.Option.Model, b.Option.Tier, "configured_preset"
		} else {
			reason = "preset_lab_mismatch"
		}
	} else if claudeFamily(actual.Model) != "" {
		ordered, e := h.Queries.AgentHasRuntimeOrder(ctx, agent.ID)
		if e != nil {
			return e
		}
		if !ordered {
			tier = runpreset.ClaudeDifficultyTier(work, rule)
			family = "sonnet"
			if tier == runpreset.Deep {
				family = "opus"
			}
			actual.Lab, proposed.Lab = "anthropic", "anthropic"
			proposed.Model, reason = claudeTierModel(actual.Model, family, models)
		}
	}
	if resumed {
		proposed, reason = actual, "session_affinity"
	}
	difficulty := map[runpreset.Work]string{runpreset.Routine: "easy", runpreset.Standard: "medium", runpreset.Protected: "hard"}[work]
	log := map[string]any{
		"run": id, "difficulty": difficulty, "rule": rule, "reason": reason,
		"actual_model": actual.Model, "actual_lab": actual.Lab,
		"proposed_model": proposed.Model, "proposed_lab": proposed.Lab, "proposed_family": family, "proposed_tier": tier,
		"applied": false, "usd_difference": nil, "usd_reason": "token_and_price_evidence_missing",
		"observed_at": time.Now().UTC(), "quota_reason": "account_binding_missing",
	}
	raw, err := json.Marshal(log)
	if err != nil {
		return err
	}
	tag, err := h.DB.Exec(ctx, `UPDATE agent_task_queue
		SET context=jsonb_set(COALESCE(context,'{}'::jsonb),'{difficulty_routing}',$2::jsonb)
		WHERE id=$1 AND agent_id=$3 AND runtime_id=$5 AND dispatched_at=$6
			AND status IN ('dispatched','running','waiting_local_directory','completed','failed','cancelled')
			AND (context->'difficulty_routing'->>'run' IS DISTINCT FROM $4)`,
		task.ID, raw, task.AgentID, id, task.RuntimeID, task.DispatchedAt)
	if err != nil {
		return fmt.Errorf("record difficulty routing: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}

	// Usage reporting also checks for the record after persisting usage.
	// Whichever write commits last can see the earlier write.
	rows, err := h.Queries.GetTaskUsage(ctx, task.ID)
	if err != nil || len(rows) == 0 {
		return err
	}
	usage := make([]TaskUsagePayload, 0, len(rows))
	for _, row := range rows {
		payload := TaskUsagePayload{
			Provider: row.Provider, Model: row.Model, InputTokens: row.InputTokens,
			OutputTokens: row.OutputTokens, CacheReadTokens: row.CacheReadTokens,
			CacheWriteTokens: row.CacheWriteTokens,
		}
		if row.CreditsMicros.Valid {
			payload.CreditsMicros = &row.CreditsMicros.Int64
		}
		usage = append(usage, payload)
	}
	delta, usdReason := difficultyCostDelta(actual.Model, proposed.Model, usage)
	return h.writeDifficultyCost(ctx, *task, delta, usdReason, true)
}

func claudeFamily(model string) string {
	model = model[strings.LastIndexAny(model, ":/")+1:]
	for _, family := range []string{"sonnet", "opus", "haiku", "fable"} {
		if strings.HasPrefix(model, "claude-"+family+"-") {
			return family
		}
	}
	return ""
}

func claudeTierModel(actual, family string, models []ModelEntry) (string, string) {
	if claudeFamily(actual) == family {
		return actual, "catalog_tier"
	}
	// A custom route can only use candidates under the same route prefix.
	route := actual[:strings.LastIndexAny(actual, ":/")+1]
	if len(models) == 0 {
		switch family {
		case "opus":
			return route + "claude-opus-5-6", "catalog_tier_fallback"
		case "sonnet":
			return route + "claude-sonnet-5-6", "catalog_tier_fallback"
		}
	}
	first, reason := "", "catalog_tier_unavailable"
	for _, model := range models {
		if model.ID[:strings.LastIndexAny(model.ID, ":/")+1] != route || claudeFamily(model.ID) != family {
			continue
		}
		if model.Default {
			return model.ID, "catalog_tier"
		}
		if first == "" {
			first, reason = model.ID, "catalog_tier"
		}
	}
	return first, reason
}

func difficultyCostDelta(actual, proposed string, usage []TaskUsagePayload) (*float64, string) {
	if actual == "" || proposed == "" {
		return nil, "model_unavailable"
	}
	if len(usage) != 1 {
		return nil, "single_model_usage_unavailable"
	}
	u := usage[0]
	if u.InputTokens < 0 || u.OutputTokens < 0 || u.CacheReadTokens < 0 || u.CacheWriteTokens < 0 ||
		(u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheReadTokens == 0 && u.CacheWriteTokens == 0) || u.CreditsMicros != nil {
		return nil, "token_evidence_missing"
	}
	from, fromOK := metrics.PriceForRuntimeModel(u.Provider, actual)
	to, toOK := metrics.PriceForRuntimeModel(u.Provider, proposed)
	reported, reportedOK := metrics.PriceForRuntimeModel(u.Provider, u.Model)
	if !fromOK || !toOK || !reportedOK {
		return nil, "price_evidence_missing"
	}
	if reported != from {
		return nil, "usage_model_mismatch"
	}
	delta := (float64(u.InputTokens)*(to.InputPerM-from.InputPerM) +
		float64(u.OutputTokens)*(to.OutputPerM-from.OutputPerM) +
		float64(u.CacheReadTokens)*(to.CacheReadPerM-from.CacheReadPerM) +
		float64(u.CacheWriteTokens)*(to.CacheWritePerM-from.CacheWritePerM)) / 1_000_000
	return &delta, "same_tokens_list_rates"
}

func (h *Handler) recordDifficultyCost(ctx context.Context, task db.AgentTaskQueue, usage []TaskUsagePayload) error {
	// The task loaded at request entry may predate the routing observation.
	current, err := h.Queries.GetAgentTask(ctx, task.ID)
	if err != nil {
		return err
	}
	var observation struct {
		Routing struct {
			Run      string `json:"run"`
			Actual   string `json:"actual_model"`
			Proposed string `json:"proposed_model"`
		} `json:"difficulty_routing"`
	}
	if json.Unmarshal(current.Context, &observation) != nil {
		return nil
	}
	routing := observation.Routing
	if routing.Run != uuidToString(task.ID) {
		return nil
	}
	delta, reason := difficultyCostDelta(routing.Actual, routing.Proposed, usage)
	return h.writeDifficultyCost(ctx, task, delta, reason, false)
}

func (h *Handler) writeDifficultyCost(ctx context.Context, task db.AgentTaskQueue, delta *float64, reason string, backfill bool) error {
	_, err := h.DB.Exec(ctx, `UPDATE agent_task_queue
		SET context = jsonb_set(context, '{difficulty_routing}', context->'difficulty_routing'
			|| jsonb_build_object('usd_difference', $2::float8, 'usd_reason', $3::text))
		WHERE id=$1 AND context->'difficulty_routing'->>'run'=$4
			AND dispatched_at IS NOT DISTINCT FROM $5 AND agent_id=$6 AND runtime_id=$7
			AND (NOT $8::boolean OR context->'difficulty_routing'->>'usd_reason'='token_and_price_evidence_missing')`,
		task.ID, delta, reason, uuidToString(task.ID), task.DispatchedAt, task.AgentID, task.RuntimeID, backfill)
	return err
}
