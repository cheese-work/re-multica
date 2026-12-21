package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/multica-ai/multica/server/internal/runpreset"
	"github.com/multica-ai/multica/server/pkg/agent"
)

// RunPresetPreviewResponse compares one agent's opt-in Eco, Balanced and Deep
// settings on its own runtime. Current is what the agent runs today.
type RunPresetPreviewResponse struct {
	AgentID        string             `json:"agent_id"`
	PolicyRevision string             `json:"policy_revision"`
	RuntimeID      string             `json:"runtime_id"`
	Work           runpreset.Work     `json:"work"`
	Current        map[string]string  `json:"current"`
	Options        []runpreset.Option `json:"options"`
}

// PreviewAgentRunPresets reads the agent's opt-in policy from workspace
// settings (`run_presets.<agent id>`) and checks each tier against the
// runtime's reported model catalog. It selects, saves and dispatches nothing.
// Without a policy entry the endpoint answers 404.
func (h *Handler) PreviewAgentRunPresets(w http.ResponseWriter, r *http.Request) {
	a, ok := h.loadAgentForUser(w, r, chi.URLParam(r, "id"))
	if !ok || !h.canManageAgent(w, r, a) {
		return
	}
	query := r.URL.Query()
	if len(query) != 1 || len(query["work"]) != 1 {
		writeError(w, http.StatusBadRequest, "work must be given exactly once")
		return
	}
	ws, err := h.getWorkspace(r.Context(), a.WorkspaceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load workspace")
		return
	}
	var settings struct {
		RunPresets map[string]json.RawMessage `json:"run_presets"`
	}
	_ = json.Unmarshal(ws.Settings, &settings)
	raw, ok := settings.RunPresets[uuidToString(a.ID)]
	if !ok {
		writeError(w, http.StatusNotFound, "run presets are not enabled for this agent")
		return
	}
	doc, err := runpreset.DecodeDocument(raw)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	runtimeID, provider := uuidToString(a.RuntimeID), ""
	if rt, err := h.Queries.GetAgentRuntime(r.Context(), a.RuntimeID); err == nil {
		provider = rt.Provider
	}
	catalog, _ := h.currentModelCatalog(r.Context(), runtimeID, provider)
	// No trusted per-revision outcome source exists yet, so Eco evidence is
	// always missing and Eco stays unavailable.
	work := runpreset.Work(query.Get("work"))
	options, err := runpreset.Compare(doc, uuidToString(a.WorkspaceID), uuidToString(a.ID), runtimeID, work, nil, catalogSupport(catalog, provider))
	switch {
	case errors.Is(err, runpreset.ErrWork):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, RunPresetPreviewResponse{
		AgentID: uuidToString(a.ID), PolicyRevision: doc.Revision, RuntimeID: runtimeID, Work: work,
		Current: map[string]string{"model": a.Model.String, "effort": a.ThinkingLevel.String},
		Options: options,
	})
}

// catalogSupport fails closed: a runtime that has not reported a catalog
// supports nothing, and an effort must be listed for the model when the
// catalog lists levels, otherwise known to the provider.
func catalogSupport(catalog *ModelCatalogSnapshot, provider string) func(model, effort string) string {
	return func(model, effort string) string {
		if catalog == nil {
			return "catalog_unreported"
		}
		for _, m := range catalog.Models {
			if m.ID != model {
				continue
			}
			if m.Thinking != nil && len(m.Thinking.SupportedLevels) > 0 {
				if slices.ContainsFunc(m.Thinking.SupportedLevels, func(l ThinkingLevel) bool { return l.Value == effort }) {
					return ""
				}
			} else if agent.IsKnownThinkingValue(provider, effort) {
				return ""
			}
			return "effort_unsupported"
		}
		for _, m := range catalog.UnavailableModels {
			if m.ID == model {
				return "model_unavailable"
			}
		}
		return "model_unsupported"
	}
}
