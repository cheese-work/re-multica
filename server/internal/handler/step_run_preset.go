package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/runpreset"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// applyStepRunPreset gives a run that a workflow step started the model and
// thinking level of the tier the step names (RC-331). It applies when the
// workspace opts in with run_preset_steps and the agent has a policy under
// run_presets; otherwise, the agent's
// own settings stay. The tier is bound by runpreset.BindWork on the agent's
// own runtime, so an Eco step without cleared quality evidence runs Balanced
// and only a Deep step runs Deep. The runtime's reported catalog must list
// the model and level, and the model must be in the agent's own lab so
// cross-lab review stays independent. A tier that fails any of these returns
// why as denied: the run never falls back to the agent's own model. err is a
// read failure, for redelivery.
func (h *Handler) applyStepRunPreset(ctx context.Context, task *db.AgentTaskQueue, issue db.Issue, agent db.Agent, runtime db.AgentRuntime, response *AgentTaskResponse) (denied string, err error) {
	if response == nil || response.Agent == nil || !task.WorkflowStep.Valid {
		return "", nil
	}
	out := response.Agent
	def, _, err := issueworkflow.ForProject(ctx, h.Queries, issue.WorkspaceID, issue.ProjectID)
	if err != nil || def == nil {
		return "", readErr("workflow", err)
	}
	step, _ := def.Step(task.WorkflowStep.String)
	work, ok := runpreset.StepWork(runpreset.Tier(step.Preset))
	if !ok {
		return "", nil
	}
	ws, err := h.Queries.GetWorkspace(ctx, issue.WorkspaceID)
	if err != nil {
		return "", readErr("workspace", err)
	}
	var settings struct {
		Enabled    bool                       `json:"run_preset_steps"`
		RunPresets map[string]json.RawMessage `json:"run_presets"`
	}
	_ = json.Unmarshal(ws.Settings, &settings)
	raw, ok := settings.RunPresets[uuidToString(agent.ID)]
	if !settings.Enabled || !ok {
		return "", nil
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
		return step.Preset + ": " + err.Error(), nil
	}
	response.stepPreset = &db.RecordWorkflowStepPresetAttemptParams{
		TaskID: task.ID, DispatchedAt: task.DispatchedAt, WorkspaceID: issue.WorkspaceID, RuntimeID: runtime.ID,
		Tier: string(b.Option.Tier), Model: b.Option.Model, Effort: b.Option.Effort,
		PolicyRevision: d.Revision, PresetRevision: b.Option.Source,
	}
	out.Model, out.ThinkingLevel = b.Option.Model, b.Option.Effort
	i := slices.IndexFunc(models, func(m ModelEntry) bool { return m.ID == out.Model })
	if i < 0 || !slices.ContainsFunc(models[i].ServiceTiers, func(t ModelServiceTier) bool { return t.ID == out.ServiceTier }) {
		out.ServiceTier = ""
	}
	return "", nil
}

// readErr reports a failed read without wrapping pgx.ErrNoRows, so the claim
// keeps the task for redelivery instead of cancelling it.
func readErr(what string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("read %s: %v", what, err)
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

// hydrateWorkflowStepPresets uses frozen claim metadata, never today's workflow.
func (h *Handler) hydrateWorkflowStepPresets(ctx context.Context, tasks []db.AgentTaskQueue, resp []AgentTaskResponse) {
	if len(tasks) == 0 {
		return
	}
	ids := make([]pgtype.UUID, len(tasks))
	for i, task := range tasks {
		ids[i] = task.ID
	}
	rows, err := h.Queries.ListWorkflowStepPresetLabels(ctx, ids)
	if err != nil {
		slog.Warn("list workflow step preset labels failed", "error", err)
		return
	}
	byTask := make(map[string]*TaskPresetData, len(rows))
	for _, row := range rows {
		byTask[uuidToString(row.TaskID)] = &TaskPresetData{Tier: row.Tier, Effort: row.Effort}
	}
	for i := range resp {
		resp[i].Preset = byTask[resp[i].ID]
	}
}
