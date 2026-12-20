package handler

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentsecret"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/agent"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// platformCredential matches Multica task, daemon, OAuth and personal tokens.
var platformCredential = regexp.MustCompile(`\b(mat|mdt|moa|mor|mul)_[A-Za-z0-9_-]{8,}`)

// proposedAgentConfig: a nil field keeps the current value; "" clears model,
// thinking_level and service_tier, and [] clears custom_args.
type proposedAgentConfig struct {
	RuntimeID     *string   `json:"runtime_id,omitempty"`
	Model         *string   `json:"model,omitempty"`
	ThinkingLevel *string   `json:"thinking_level,omitempty"`
	ServiceTier   *string   `json:"service_tier,omitempty"`
	CustomArgs    *[]string `json:"custom_args,omitempty"`
}

type agentConfigProposalRequest struct {
	proposedAgentConfig
	Reason     string `json:"reason"`
	RequestKey string `json:"request_key"`
}

// AgentConfigProposalResponse echoes the stored change set, never current values.
type AgentConfigProposalResponse struct {
	ID         string          `json:"id"`
	Status     string          `json:"status"`
	TaskID     string          `json:"task_id"`
	SourceKind string          `json:"source_kind"`
	SourceID   string          `json:"source_id"`
	Changes    json.RawMessage `json:"changes"`
}

// CreateAgentConfigProposal records a run's proposal; it changes no setting or run.
func (h *Handler) CreateAgentConfigProposal(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeError(w, http.StatusForbidden, "only an agent run can propose agent changes")
		return
	}
	target, ok := h.loadAgentForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	// The run acts for its originator, who must be able to see the target.
	task, _, status, msg := h.agentConfigProposalSource(r, h.Queries, target.WorkspaceID)
	if status == 0 && !h.canAccessPrivateAgent(r.Context(), target, "member", uuidToString(task.OriginatorUserID), uuidToString(target.WorkspaceID)) {
		status, msg = http.StatusNotFound, "agent not found"
	}
	req, err := decodeAgentConfigProposal(r.Body)
	if status == 0 && err != nil {
		status, msg = http.StatusBadRequest, err.Error()
	}
	if status == 0 {
		status, msg = h.validateAgentConfigProposal(r, target, req.proposedAgentConfig)
	}
	if status != 0 {
		writeError(w, status, msg)
		return
	}
	storedArgs, err := h.agentCustomArgs(target)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read agent settings")
		return
	}
	before, _ := json.Marshal([]any{uuidToString(target.ID), uuidToString(target.OwnerID), target.UpdatedAt.Time.UTC().Format(time.RFC3339Nano),
		uuidToString(target.RuntimeID), target.Model.String, target.ThinkingLevel.String, target.ServiceTier.String, storedArgs})
	changes, _ := json.Marshal(req.proposedAgentConfig)
	input, _ := json.Marshal([]any{uuidToString(target.ID), json.RawMessage(changes), req.Reason})
	digest := sha256Hex(string(input))
	row, code, status, msg := h.saveAgentConfigProposal(r, db.CreateAgentConfigProposalParams{
		WorkspaceID: target.WorkspaceID, TargetAgentID: target.ID, RequestKey: cmp.Or(req.RequestKey, "auto:"+digest),
		InputDigest: digest, Changes: changes, Reason: req.Reason, BeforeHash: sha256Hex(string(before)),
	})
	if status != 0 {
		writeError(w, status, msg)
		return
	}
	writeJSON(w, code, AgentConfigProposalResponse{ID: uuidToString(row.ID), Status: row.Status, TaskID: uuidToString(row.TaskID),
		SourceKind: row.SourceKind, SourceID: uuidToString(row.SourceID), Changes: row.Changes})
}

// saveAgentConfigProposal rechecks the run under a workspace lock that deletion waits on.
func (h *Handler) saveAgentConfigProposal(r *http.Request, p db.CreateAgentConfigProposalParams) (db.AgentConfigProposal, int, int, string) {
	var row db.AgentConfigProposal
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		return row, 0, http.StatusInternalServerError, "failed to save proposal"
	}
	defer tx.Rollback(r.Context())
	q := h.Queries.WithTx(tx)
	if _, err := q.LockWorkspaceForChatSessionCreate(r.Context(), p.WorkspaceID); err != nil {
		return row, 0, http.StatusNotFound, "agent not found"
	}
	task, sourceID, status, msg := h.agentConfigProposalSource(r, q, p.WorkspaceID)
	if status != 0 {
		return row, 0, status, msg
	}
	p.RequesterAgentID, p.TaskID, p.SourceKind, p.SourceID = task.AgentID, task.ID, "comment", sourceID
	code := http.StatusCreated
	row, err = q.CreateAgentConfigProposal(r.Context(), p)
	if errors.Is(err, pgx.ErrNoRows) {
		code = http.StatusOK
		row, err = q.GetAgentConfigProposalByRequestKey(r.Context(), db.GetAgentConfigProposalByRequestKeyParams{
			WorkspaceID: p.WorkspaceID, TaskID: p.TaskID, RequestKey: p.RequestKey,
		})
		if err == nil && row.InputDigest != p.InputDigest {
			return row, 0, http.StatusConflict, "request_key was already used for a different proposal in this run"
		}
	}
	if err != nil || tx.Commit(r.Context()) != nil {
		return row, 0, http.StatusInternalServerError, "failed to save proposal"
	}
	return row, code, 0, ""
}

// decodeAgentConfigProposal accepts one object of exact, unique, non-null, credential-free fields.
func decodeAgentConfigProposal(body io.Reader) (agentConfigProposalRequest, error) {
	var req agentConfigProposalRequest
	allowed := map[string]bool{"runtime_id": true, "model": true, "thinking_level": true, "service_tier": true, "custom_args": true, "reason": true, "request_key": true}
	dec := json.NewDecoder(io.LimitReader(body, 64<<10))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return req, errors.New("request body must be a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		key, _ := tok.(string)
		var value json.RawMessage
		if err != nil || dec.Decode(&value) != nil {
			return req, errors.New("invalid request body")
		}
		switch {
		case !allowed[key]:
			return req, fmt.Errorf("unknown field %q", key)
		case fields[key] != nil:
			return req, fmt.Errorf("duplicate field %q", key)
		case bytes.Equal(value, []byte("null")):
			return req, fmt.Errorf("%s must not be null; omit it to keep the current value", key)
		}
		fields[key] = value
	}
	normalized, _ := json.Marshal(fields)
	if _, err := dec.Token(); err != nil || json.Unmarshal(normalized, &req) != nil {
		return req, errors.New("invalid request body")
	}
	if _, err := dec.Token(); err != io.EOF {
		return req, errors.New("request body must hold exactly one JSON object")
	}
	c := req.proposedAgentConfig
	req.Reason = strings.TrimSpace(req.Reason)
	switch {
	case c.RuntimeID == nil && c.Model == nil && c.ThinkingLevel == nil && c.ServiceTier == nil && c.CustomArgs == nil:
		return req, errors.New("propose at least one of runtime_id, model, thinking_level, service_tier or custom_args")
	case req.Reason == "" || utf8.RuneCountInString(req.Reason) > 500:
		return req, errors.New("reason is required and must be 500 characters or fewer")
	case len(req.RequestKey) > 128:
		return req, errors.New("request_key must be 128 characters or fewer")
	case c.CustomArgs != nil && len(*c.CustomArgs) > 0:
		return req, errors.New("custom_args can only be cleared with []; no approved argument list exists to propose")
	}
	for _, v := range []*string{&req.Reason, &req.RequestKey, c.RuntimeID, c.Model, c.ThinkingLevel, c.ServiceTier} {
		if v == nil {
			continue
		}
		if _, masked := agentsecret.MaskArgs(strings.Fields(*v)); masked || platformCredential.MatchString(*v) || strings.Contains(*v, agentsecret.ArgMask) {
			return req, errors.New("proposals must not contain credentials")
		}
	}
	return req, nil
}

// agentConfigProposalSource reads the active run and its source from server records.
func (h *Handler) agentConfigProposalSource(r *http.Request, q *db.Queries, workspaceID pgtype.UUID) (db.AgentTaskQueue, pgtype.UUID, int, string) {
	ctx := r.Context()
	taskID, _ := util.ParseUUID(r.Header.Get("X-Task-ID")) // an invalid ID matches no task
	task, err := q.GetAgentTask(ctx, taskID)
	if err != nil || uuidToString(task.AgentID) != r.Header.Get("X-Agent-ID") {
		return task, pgtype.UUID{}, http.StatusForbidden, "only an agent run can propose agent changes"
	}
	if task.Status != "running" && task.Status != "dispatched" {
		return task, pgtype.UUID{}, http.StatusForbidden, "this run is no longer active"
	}
	if task.TriggerCommentID.Valid && !task.ChatSessionID.Valid {
		comment, err := q.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{ID: task.TriggerCommentID, WorkspaceID: workspaceID})
		if err != nil {
			return task, pgtype.UUID{}, http.StatusNotFound, "agent not found"
		}
		if !comment.DeletedAt.Valid && comment.IssueID == task.IssueID {
			return task, comment.ID, 0, ""
		}
	}
	return task, pgtype.UUID{}, http.StatusConflict, "this run has no source comment to attach a proposal to"
}

// validateAgentConfigProposal checks the agent's resulting configuration, kept values included.
func (h *Handler) validateAgentConfigProposal(r *http.Request, existing db.Agent, c proposedAgentConfig) (int, string) {
	provider := ""
	if c.RuntimeID != nil {
		id, err := util.ParseUUID(*c.RuntimeID)
		if err != nil {
			return http.StatusBadRequest, "invalid runtime_id"
		}
		runtime, err := h.Queries.GetAgentRuntimeForWorkspace(r.Context(), db.GetAgentRuntimeForWorkspaceParams{ID: id, WorkspaceID: existing.WorkspaceID})
		if err != nil {
			return http.StatusBadRequest, "invalid runtime_id"
		}
		if runtime.Visibility == "private" && !service.RuntimeAllowsUser(runtime, existing.OwnerID) {
			return http.StatusForbidden, "the agent owner does not have access to this runtime"
		}
		provider = runtime.Provider
	} else if p, ok := h.resolveAgentProvider(r, existing.WorkspaceID, existing.RuntimeID); ok {
		provider = p
	} else {
		return http.StatusBadRequest, "cannot resolve agent runtime"
	}
	if provider == "qoder_cloud" {
		return http.StatusBadRequest, "proposals are not supported for this runtime"
	}
	if c.CustomArgs == nil {
		args, err := h.agentCustomArgs(existing)
		if err != nil {
			return http.StatusInternalServerError, "failed to read existing custom_args"
		}
		if err := agent.ValidateCustomArgs(provider, args); err != nil {
			return http.StatusBadRequest, err.Error()
		}
	}
	// Without catalog evidence for effort or tier, both must end up cleared.
	model := proposedText(existing.Model, c.Model)
	switch {
	case agent.ModelKnownIncompatibleWithProvider(provider, model):
		return http.StatusBadRequest, fmt.Sprintf("model %q does not fit runtime %q; propose a model for it or model \"\" to clear it", model, provider)
	case proposedText(existing.ThinkingLevel, c.ThinkingLevel) != "" || proposedText(existing.ServiceTier, c.ServiceTier) != "":
		return http.StatusBadRequest, `propose thinking_level "" and service_tier ""; setting or keeping them is not supported yet`
	}
	return 0, ""
}

func proposedText(current pgtype.Text, proposed *string) string {
	if proposed != nil {
		return *proposed
	}
	return current.String
}
