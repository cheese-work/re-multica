package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/runpreset"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const workspaceSettingsOperation = "workspace.settings.patch.v1"
const workspaceSettingsWaiting = "Waiting for independent review"

type workspaceConfigPatch struct {
	Limits  json.RawMessage            `json:"provider_limits,omitempty"`
	Context *string                    `json:"context,omitempty"`
	Steps   json.RawMessage            `json:"run_preset_steps,omitempty"`
	Presets map[string]json.RawMessage `json:"run_presets,omitempty"`
}

type workspaceConfigChange struct {
	Before workspaceConfigPatch `json:"before"`
	After  workspaceConfigPatch `json:"after"`
}

func (h *Handler) CreateWorkspaceConfigProposal(w http.ResponseWriter, r *http.Request) {
	h.createWorkspaceConfigProposal(w, r, workspaceSettingsOperation)
}

func decodeWorkspaceConfigProposal(r *http.Request, allowedFields ...string) (workspaceConfigPatch, string, string, error) {
	var input struct {
		Context    json.RawMessage `json:"context"`
		Settings   json.RawMessage `json:"settings"`
		Reason     string          `json:"reason"`
		RequestKey string          `json:"request_key"`
	}
	var patch workspaceConfigPatch
	raw, err := decodeConfigProposalObject(r.Body, allowedFields...)
	if err != nil || json.Unmarshal(raw, &input) != nil {
		return patch, "", "", errors.New("invalid workspace proposal fields")
	}
	if len(input.Context) != 0 && (json.Unmarshal(input.Context, &patch.Context) != nil || patch.Context == nil) {
		return patch, "", "", errors.New("context must be a string")
	}
	if len(input.Settings) != 0 {
		settings, err := decodeConfigProposalObject(strings.NewReader(string(input.Settings)), "run_presets", "run_preset_steps", "provider_limits")
		if err != nil || json.Unmarshal(settings, &patch) != nil {
			return patch, "", "", errors.New("settings accepts run_presets, run_preset_steps and provider_limits")
		}
	}
	if len(patch.Steps) != 0 && string(patch.Steps) != "true" && string(patch.Steps) != "false" {
		return patch, "", "", errors.New("run_preset_steps must be boolean")
	}
	reason := strings.TrimSpace(input.Reason)
	if reason == "" || len([]rune(reason)) > 500 || len(input.RequestKey) > 128 ||
		configProposalHasCredential(reason) || configProposalHasCredential(input.RequestKey) {
		return patch, "", "", errors.New("provide a reason up to 500 characters and a request key up to 128 bytes without credentials")
	}
	return patch, reason, input.RequestKey, nil
}

func workspaceConfigRevision(ws db.Workspace) string {
	raw, _ := json.Marshal([]any{ws.Context, json.RawMessage(ws.Settings)})
	mac := hmac.New(sha256.New, auth.JWTSecret())
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *Handler) prepareWorkspaceConfigPatch(ctx context.Context, q *db.Queries, tx pgx.Tx, ws db.Workspace, patch workspaceConfigPatch) (workspaceConfigChange, db.UpdateWorkspaceParams, error) {
	change := workspaceConfigChange{After: patch}
	params := db.UpdateWorkspaceParams{ID: ws.ID}
	if patch.Context != nil {
		if configProposalHasCredential(*patch.Context) || configProposalHasCredential(ws.Context.String) || strings.ContainsRune(*patch.Context, 0) {
			return change, params, errors.New("context contains a credential or invalid character")
		}
		change.Before.Context = &ws.Context.String
		params.Context = pgtype.Text{String: *patch.Context, Valid: true}
	}
	if len(patch.Limits) != 0 || len(patch.Steps) != 0 || len(patch.Presets) != 0 {
		var settings map[string]json.RawMessage
		if err := json.Unmarshal(ws.Settings, &settings); err != nil || settings == nil {
			return change, params, errors.New("current workspace settings are not an object")
		}
		if len(patch.Limits) != 0 {
			if err := validateProviderLimits(patch.Limits); err != nil {
				return change, params, err
			}
			change.Before.Limits = settings["provider_limits"]
			settings["provider_limits"] = patch.Limits
		}
		if len(patch.Steps) != 0 {
			previous := settings["run_preset_steps"]
			if string(previous) == "true" || string(previous) == "false" {
				change.Before.Steps = previous
			}
			settings["run_preset_steps"] = patch.Steps
		}
		if len(patch.Presets) != 0 {
			presets := map[string]json.RawMessage{}
			if raw := settings["run_presets"]; raw != nil && (json.Unmarshal(raw, &presets) != nil || presets == nil) {
				return change, params, errors.New("current run_presets is not an object")
			}
			change.Before.Presets = make(map[string]json.RawMessage, len(patch.Presets))
			for id, raw := range patch.Presets {
				if !h.validWorkspaceRunPreset(ctx, q, tx, ws.ID, id, raw) {
					return change, params, errors.New("run preset must match a workspace agent, its current runtime and supported model and effort")
				}
				if before := presets[id]; before != nil {
					doc, err := runpreset.DecodeDocument(before)
					if err != nil || workspacePresetHasCredential(doc) {
						return change, params, errors.New("the existing run preset cannot be safely previewed")
					}
					change.Before.Presets[id] = before
				} else {
					change.Before.Presets[id] = json.RawMessage("null")
				}
				if string(raw) == "null" {
					delete(presets, id)
				} else {
					presets[id] = raw
				}
			}
			settings["run_presets"], _ = json.Marshal(presets)
		}
		params.Settings, _ = json.Marshal(settings)
	}
	if !params.Context.Valid && params.Settings == nil {
		return change, params, errors.New("provide context or a supported settings patch")
	}
	return change, params, nil
}

func (h *Handler) validWorkspaceRunPreset(ctx context.Context, q *db.Queries, tx pgx.Tx, workspaceID pgtype.UUID, id string, raw json.RawMessage) bool {
	agentID, err := util.ParseUUID(id)
	if err != nil || uuidToString(agentID) != id {
		return false
	}
	if string(raw) == "null" {
		return true
	}
	doc, err := runpreset.DecodeDocument(raw)
	if err != nil || len(doc.Tiers) == 0 || workspacePresetHasCredential(doc) {
		return false
	}
	if tx != nil {
		// The workspace is already locked. Do not wait on an agent or runtime writer.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM agent a JOIN agent_runtime r ON r.id = a.runtime_id
			WHERE a.id = $1 AND a.workspace_id = $2 FOR SHARE OF a,r NOWAIT`, agentID, workspaceID); err != nil {
			return false
		}
	}
	a, err := q.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: agentID, WorkspaceID: workspaceID})
	if err != nil || doc.Runtime != uuidToString(a.RuntimeID) {
		return false
	}
	runtime, err := q.GetAgentRuntimeForWorkspace(ctx, db.GetAgentRuntimeForWorkspaceParams{ID: a.RuntimeID, WorkspaceID: workspaceID})
	if err != nil {
		return false
	}
	catalog, _ := h.currentModelCatalog(ctx, doc.Runtime, runtime.Provider)
	if catalog == nil {
		return false
	}
	supports := catalogSupports(catalog.Models)
	options, err := runpreset.Compare(doc, uuidToString(workspaceID), id, doc.Runtime, runpreset.Routine, nil, func(model, effort string) string {
		if !sameLabTier(a.Model.String, runtime.Provider, model) {
			return "model_outside_agent_lab"
		}
		return supports(model, effort)
	})
	if err != nil {
		return false
	}
	for _, option := range options {
		switch option.Reason {
		case "", "not_offered", "quality_evidence_missing":
		default:
			return false
		}
	}
	return true
}

func workspacePresetHasCredential(doc runpreset.Document) bool {
	decoded, _ := json.Marshal(doc)
	return configProposalHasCredential(string(decoded))
}

func (h *Handler) checkWorkspaceConfigApproval(w http.ResponseWriter, r *http.Request, q *db.Queries, tx pgx.Tx, p db.AgentConfigProposal, ws db.Workspace, generation string) (db.UpdateWorkspaceParams, bool) {
	var change workspaceConfigChange
	if !configApprovalCurrent(p, workspaceConfigRevision(ws), generation) || json.Unmarshal(p.Changes, &change) != nil {
		writeError(w, http.StatusConflict, "workspace settings proposal is no longer current")
		return db.UpdateWorkspaceParams{}, false
	}
	current, params, err := h.prepareWorkspaceConfigPatch(r.Context(), q, tx, ws, change.After)
	if err != nil || !jsonEqual(current.Before, change.Before) {
		writeError(w, http.StatusConflict, "workspace settings proposal is no longer valid")
		return db.UpdateWorkspaceParams{}, false
	}
	return params, true
}
