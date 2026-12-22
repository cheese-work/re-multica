package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/runpreset"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// applyStepRunPreset gives a run that a workflow step started the model and
// thinking level of the tier the step names (RC-331). It needs the workspace
// opt-in run_preset_steps and the agent's policy under run_presets. The tier
// is bound by runpreset.BindWork on the agent's own runtime, so an Eco step
// without cleared quality evidence runs Balanced and only a Deep step runs
// Deep, and the runtime's reported catalog must list the model and level.
// The tier's model must be in the agent's own lab, so cross-lab review stays
// independent.
// Otherwise, or when the task has a reserved preset, the agent's own
// settings stay. Best effort, like the workflow brief.
func (h *Handler) applyStepRunPreset(ctx context.Context, task *db.AgentTaskQueue, issue db.Issue, agent db.Agent, runtime db.AgentRuntime, out *TaskAgentData) {
	if out == nil || !task.WorkflowStep.Valid {
		return
	}
	def, _, err := issueworkflow.ForProject(ctx, h.Queries, issue.WorkspaceID, issue.ProjectID)
	if err != nil || def == nil {
		return
	}
	step, _ := def.Step(task.WorkflowStep.String)
	work, ok := runpreset.StepWork(runpreset.Tier(step.Preset))
	if !ok {
		return
	}
	ws, err := h.Queries.GetWorkspace(ctx, issue.WorkspaceID)
	if err != nil {
		return
	}
	var settings struct {
		Enabled    bool                       `json:"run_preset_steps"`
		RunPresets map[string]json.RawMessage `json:"run_presets"`
	}
	_ = json.Unmarshal(ws.Settings, &settings)
	raw, ok := settings.RunPresets[uuidToString(agent.ID)]
	if !settings.Enabled || !ok {
		return
	}
	if _, err := h.Queries.GetAgentTaskRunPreset(ctx, task.ID); !errors.Is(err, pgx.ErrNoRows) {
		return // a reservation, or an unreadable one, is never overridden
	}
	var models []ModelEntry
	if catalog, _ := h.currentModelCatalog(ctx, uuidToString(runtime.ID), runtime.Provider); catalog != nil {
		models = catalog.Models
	}
	d, err := runpreset.DecodeDocument(raw)
	var b runpreset.Binding
	if err == nil {
		b, err = runpreset.BindWork(d, uuidToString(agent.WorkspaceID), uuidToString(agent.ID), uuidToString(agent.RuntimeID), work, nil, false, catalogSupports(models))
	}
	if err == nil && !sameLabTier(agent.Model.String, runtime.Provider, b.Option.Model) {
		err = errors.New("tier model is outside the agent's model lab")
	}
	if err != nil {
		slog.Info("task claim: step run preset not applied; agent settings kept",
			"task_id", uuidToString(task.ID), "step", step.StatusKey, "preset", step.Preset, "error", err)
		return
	}
	out.Model, out.ThinkingLevel = b.Option.Model, b.Option.Effort
	i := slices.IndexFunc(models, func(m ModelEntry) bool { return m.ID == out.Model })
	if i < 0 || !slices.ContainsFunc(models[i].ServiceTiers, func(t ModelServiceTier) bool { return t.ID == out.ServiceTier }) {
		out.ServiceTier = ""
	}
}

// catalogSupports reports why a runtime's reported models cannot run a model
// and thinking level, or "" when they can. No catalog supports nothing.
func catalogSupports(models []ModelEntry) func(model, effort string) string {
	return func(model, effort string) string {
		i := slices.IndexFunc(models, func(m ModelEntry) bool { return model != "" && m.ID == model })
		switch {
		case i < 0:
			return "model_unlisted"
		case effort != "" && (models[i].Thinking == nil ||
			!slices.ContainsFunc(models[i].Thinking.SupportedLevels, func(l ThinkingLevel) bool { return l.Value == effort })):
			return "effort_unlisted"
		}
		return ""
	}
}

// sameLabTier reports whether a tier's model is in the agent's own lab: its
// model's lab, or its runtime provider's lab when it sets no model. Unknown
// labs never match.
func sameLabTier(agentModel, provider, tierModel string) bool {
	home := agentreview.LabForModel(agentModel)
	if agentModel == "" {
		home = agentreview.LabForProvider(provider)
	}
	return home != "" && agentreview.LabForModel(tierModel) == home
}
