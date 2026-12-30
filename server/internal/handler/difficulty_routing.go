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

// recordDifficultyRouting records the decision before applying any override.
// A retry inherits context, so the immutable key is scoped to this task ID.
func (h *Handler) recordDifficultyRouting(ctx context.Context, task *db.AgentTaskQueue, issue db.Issue, agent db.Agent, runtime db.AgentRuntime, resp *AgentTaskResponse) error {
	if resp.Agent == nil {
		return nil
	}
	var previous struct {
		Routing struct {
			Run         string `json:"run"`
			Dispatch    string `json:"dispatch"`
			Astra       bool   `json:"astra_enabled"`
			Resume      bool   `json:"preserve_session_model"`
			Applied     bool   `json:"applied"`
			ActualModel string `json:"actual_model"`
			Fallback    string `json:"fallback_model"`
		} `json:"difficulty_routing"`
	}
	_ = json.Unmarshal(task.Context, &previous)
	id := uuidToString(task.ID)
	dispatch := task.DispatchedAt.Time.UTC().Format(time.RFC3339Nano)
	prior := previous.Routing
	if prior.Run == id && (prior.Dispatch == "" || prior.Dispatch == dispatch) {
		resp.CodexDifficultyRouting = (prior.Astra || prior.Resume) && resp.codexDifficultySupported
		if resp.CodexDifficultyRouting && prior.Applied {
			resp.Agent.Model, resp.RoutedModelFallback = prior.ActualModel, prior.Fallback
		}
		return nil
	}
	ws, err := h.Queries.GetWorkspace(ctx, issue.WorkspaceID)
	if err != nil {
		return err
	}
	var settings struct {
		Policies map[string]json.RawMessage `json:"run_presets"`
		Astra    bool                       `json:"difficulty_astra"`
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
	resumed := resp.PriorSessionID != "" || !task.ForceFreshSession && task.SessionID.Valid && task.SessionID.String != ""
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
	candidate := difficultyCodexCandidate(runtime.Provider, actual.Model, work)
	codex := runtime.Provider == "codex" && resp.stepPreset == nil
	audit := settings.Astra && codex && resp.codexDifficultySupported
	preserveSession := audit && resumed
	if !audit && codex && resp.codexDifficultySupported && resp.PriorSessionID != "" {
		// Turning the switch off stops new upgrades. A session that already
		// used the router still resumes with its persisted model.
		err = h.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_task_queue
			WHERE agent_id=$1 AND issue_id=$2 AND runtime_id=$3 AND session_id=$4
			AND context->'difficulty_routing'->>'astra_enabled'='true')`,
			agent.ID, task.IssueID, runtime.ID, resp.PriorSessionID).Scan(&preserveSession)
		if err != nil {
			return fmt.Errorf("read routed Codex session: %w", err)
		}
	}
	apply := false
	switch {
	case resumed:
		proposed, reason = actual, "session_affinity"
	case codex && candidate != "":
		proposed.Model, tier, reason = candidate, runpreset.Deep, "astra_switch_off"
		if settings.Astra && !resp.codexDifficultySupported {
			reason = "daemon_unsupported"
		} else if settings.Astra {
			reason = "astra_unavailable"
			if len(models) == 0 {
				h.revalidateModelCatalog(ctx, actual.Runtime)
			}
			if catalogSupports(models)(candidate, resp.Agent.ThinkingLevel) == "" {
				apply, reason = true, "astra_selected"
			}
		}
	}
	difficulty := map[runpreset.Work]string{runpreset.Routine: "easy", runpreset.Standard: "medium", runpreset.Protected: "hard"}[work]
	log := map[string]any{
		"run": id, "dispatch": dispatch, "difficulty": difficulty, "rule": rule, "reason": reason,
		"actual_model": actual.Model, "actual_lab": actual.Lab,
		"proposed_model": proposed.Model, "proposed_lab": proposed.Lab, "proposed_family": family, "proposed_tier": tier,
		"applied": apply, "usd_difference": nil, "usd_reason": "token_and_price_evidence_missing",
		"astra_enabled": audit, "preserve_session_model": preserveSession, "runtime_provider": runtime.Provider,
		"observed_at": time.Now().UTC(), "quota_reason": "account_binding_missing",
	}
	if apply {
		log["actual_model"], log["fallback_model"] = candidate, actual.Model
	}
	raw, err := json.Marshal(log)
	if err != nil {
		return err
	}
	tag, err := h.DB.Exec(ctx, `UPDATE agent_task_queue SET context=jsonb_set(COALESCE(context,'{}'::jsonb),'{difficulty_routing}',$2::jsonb) WHERE id=$1 AND agent_id=$3 AND runtime_id=$5 AND dispatched_at=$6 AND status='dispatched' AND (context->'difficulty_routing'->>'run' IS DISTINCT FROM $4 OR context->'difficulty_routing'->>'dispatch' <> $7)`, task.ID, raw, agent.ID, id, task.RuntimeID, task.DispatchedAt, dispatch)
	if err != nil {
		return fmt.Errorf("record difficulty routing: %w", err)
	}
	if tag.RowsAffected() == 1 {
		resp.CodexDifficultyRouting = audit || preserveSession
		if apply {
			resp.RoutedModelFallback = actual.Model
			resp.Agent.Model = candidate
		}
	}
	return nil
}

func difficultyCodexCandidate(provider, model string, work runpreset.Work) string {
	const astra = "gpt-6.3-astra"
	routeEnd := strings.LastIndexAny(model, ":/") + 1
	base := model[routeEnd:]
	if provider != "codex" || base == "" || base == astra || work != runpreset.Protected || !sameLabTier(base, provider, astra) {
		return ""
	}
	return model[:routeEnd] + astra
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
	if len(models) == 0 && family == "opus" {
		return route + "claude-opus-5-6", "catalog_tier_fallback"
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

func (h *Handler) recordDifficultyUsage(ctx context.Context, task db.AgentTaskQueue, usage []TaskUsagePayload, fellBack bool) error {
	var observation struct {
		Routing struct {
			Run             string `json:"run"`
			Actual          string `json:"actual_model"`
			Proposed        string `json:"proposed_model"`
			Fallback        string `json:"fallback_model"`
			PreserveSession bool   `json:"preserve_session_model"`
		} `json:"difficulty_routing"`
	}
	if json.Unmarshal(task.Context, &observation) != nil {
		return nil
	}
	routing := observation.Routing
	if routing.Run != uuidToString(task.ID) {
		return nil
	}
	patch := map[string]any{}
	if fellBack && routing.PreserveSession {
		patch["fallback_model"] = routing.Actual
		patch["reason"] = "session_model_rejected"
	} else if fellBack && routing.Fallback != "" {
		routing.Actual = routing.Fallback
		patch["actual_model"] = routing.Actual
		patch["applied"] = false
		patch["reason"] = "astra_rejected"
	}
	if len(usage) != 0 {
		if routing.PreserveSession && len(usage) == 1 && usage[0].Model != "" && usage[0].Model != "unknown" {
			routing.Actual, routing.Proposed = usage[0].Model, usage[0].Model
			patch["actual_model"], patch["proposed_model"] = routing.Actual, routing.Proposed
		}
		patch["usd_difference"], patch["usd_reason"] = difficultyCostDelta(routing.Actual, routing.Proposed, usage)
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = h.DB.Exec(ctx, `UPDATE agent_task_queue
		SET context = jsonb_set(context, '{difficulty_routing}', context->'difficulty_routing' || $2::jsonb)
		WHERE id=$1 AND context->'difficulty_routing'->>'run'=$3 AND dispatched_at=$4`, task.ID, raw, routing.Run, task.DispatchedAt)
	return err
}
