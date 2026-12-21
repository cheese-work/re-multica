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
	"slices"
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

// proposalWordBreak splits prose into tokens without quotes, brackets or edge dots; internal dots stay.
var proposalWordBreak = regexp.MustCompile(`\.*[^\pL\pN._-]+\.*|^\.+|\.+$`)

// proposedAgentConfig: nil keeps a value; "" clears model, thinking_level or service_tier; [] clears custom_args.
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
	// The run acts for its originator, who must exist and be able to see the target.
	task, sourceKind, sourceID, status, msg := h.agentConfigProposalSource(r, h.Queries, target.WorkspaceID)
	if status == 0 && (!task.OriginatorUserID.Valid || !h.canAccessPrivateAgent(r.Context(), target, "member", uuidToString(task.OriginatorUserID), uuidToString(target.WorkspaceID))) {
		status, msg = http.StatusNotFound, "agent not found"
	}
	req, err := decodeAgentConfigProposal(r.Body)
	if status == 0 && err != nil {
		status, msg = http.StatusBadRequest, err.Error()
	}
	if status != 0 {
		writeError(w, status, msg)
		return
	}
	changes, _ := json.Marshal(req.proposedAgentConfig)
	input, _ := json.Marshal([]any{uuidToString(target.ID), json.RawMessage(changes), req.Reason})
	digest := sha256Hex(string(input))
	p := db.CreateAgentConfigProposalParams{WorkspaceID: target.WorkspaceID, TargetAgentID: target.ID, RequesterAgentID: task.AgentID,
		TaskID: task.ID, SourceKind: sourceKind, SourceID: sourceID, RequestKey: cmp.Or(req.RequestKey, "auto:"+digest),
		InputDigest: digest, Changes: changes, Reason: req.Reason}
	// A retry gets its saved proposal back even if the agent has changed since.
	row, err := h.Queries.GetAgentConfigProposalByRequestKey(r.Context(), db.GetAgentConfigProposalByRequestKeyParams{
		WorkspaceID: p.WorkspaceID, TaskID: p.TaskID, RequestKey: p.RequestKey})
	code := http.StatusOK
	if err != nil {
		var storedArgs []string
		if storedArgs, status, msg = h.validateAgentConfigProposal(r, target, req.proposedAgentConfig); status == 0 {
			before, _ := json.Marshal([]any{uuidToString(target.ID), uuidToString(target.OwnerID), target.UpdatedAt.Time.UTC().Format(time.RFC3339Nano),
				uuidToString(target.RuntimeID), target.Model.String, target.ThinkingLevel.String, target.ServiceTier.String, storedArgs})
			p.BeforeHash = sha256Hex(string(before))
			row, code, status, msg = h.saveAgentConfigProposal(r, p)
		}
		if status != 0 {
			writeError(w, status, msg)
			return
		}
	}
	if row.InputDigest != digest {
		writeError(w, http.StatusConflict, "request_key was already used for a different proposal in this run")
		return
	}
	writeJSON(w, code, AgentConfigProposalResponse{ID: uuidToString(row.ID), Status: row.Status, TaskID: uuidToString(row.TaskID),
		SourceKind: row.SourceKind, SourceID: uuidToString(row.SourceID), Changes: row.Changes})
}

// saveAgentConfigProposal rechecks the run while holding the workspace, then the
// source comment or chat session and the task in the order their deletion takes them.
func (h *Handler) saveAgentConfigProposal(r *http.Request, p db.CreateAgentConfigProposalParams) (db.AgentConfigProposal, int, int, string) {
	var row db.AgentConfigProposal
	ctx := r.Context()
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return row, 0, http.StatusInternalServerError, "failed to save proposal"
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	if _, err := q.LockWorkspaceForChatSessionCreate(ctx, p.WorkspaceID); err != nil {
		return row, 0, http.StatusNotFound, "agent not found"
	}
	for _, rows := range []string{"comment WHERE id = (SELECT trigger_comment_id FROM agent_task_queue WHERE id = $1) FOR SHARE",
		"chat_session WHERE id = (SELECT chat_session_id FROM agent_task_queue WHERE id = $1) FOR KEY SHARE", "agent_task_queue WHERE id = $1 FOR SHARE"} {
		if _, err := tx.Exec(ctx, "SELECT 1 FROM "+rows, p.TaskID); err != nil {
			return row, 0, http.StatusInternalServerError, "failed to save proposal"
		}
	}
	if _, _, _, status, msg := h.agentConfigProposalSource(r, q, p.WorkspaceID); status != 0 {
		return row, 0, status, msg
	}
	code := http.StatusCreated
	row, err = q.CreateAgentConfigProposal(ctx, p)
	if errors.Is(err, pgx.ErrNoRows) {
		code = http.StatusOK
		row, err = q.GetAgentConfigProposalByRequestKey(ctx, db.GetAgentConfigProposalByRequestKeyParams{
			WorkspaceID: p.WorkspaceID, TaskID: p.TaskID, RequestKey: p.RequestKey,
		})
	}
	if err != nil || tx.Commit(ctx) != nil {
		return row, 0, http.StatusInternalServerError, "failed to save proposal"
	}
	return row, code, 0, ""
}

// decodeAgentConfigProposal accepts one object of exact, unique, non-null, credential-free fields.
func decodeAgentConfigProposal(body io.Reader) (agentConfigProposalRequest, error) {
	var req agentConfigProposalRequest
	allowed := map[string]bool{"runtime_id": true, "model": true, "thinking_level": true, "service_tier": true, "custom_args": true, "reason": true, "request_key": true}
	limited := &io.LimitedReader{R: body, N: 64<<10 + 1}
	dec := json.NewDecoder(limited)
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
	if _, err := dec.Token(); err != io.EOF || limited.N == 0 {
		return req, errors.New("request body must hold exactly one JSON object of at most 64 KiB")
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
		if _, masked := agentsecret.MaskArgs(append(strings.Fields(*v), proposalWordBreak.Split(*v, -1)...)); masked ||
			platformCredential.MatchString(*v) || strings.Contains(*v, agentsecret.ArgMask) {
			return req, errors.New("proposals must not contain credentials")
		}
	}
	return req, nil
}

// agentConfigProposalSource reads the active run and its source from server
// records: an issue run's trigger comment, or the newest message of the input a
// direct-chat run owns in the originator's chat with the requester.
func (h *Handler) agentConfigProposalSource(r *http.Request, q *db.Queries, workspaceID pgtype.UUID) (db.AgentTaskQueue, string, pgtype.UUID, int, string) {
	ctx := r.Context()
	taskID, _ := util.ParseUUID(r.Header.Get("X-Task-ID")) // an invalid ID matches no task
	task, err := q.GetAgentTask(ctx, taskID)
	if err != nil || uuidToString(task.AgentID) != r.Header.Get("X-Agent-ID") {
		return task, "", pgtype.UUID{}, http.StatusForbidden, "only an agent run can propose agent changes"
	}
	if task.Status != "running" && task.Status != "dispatched" {
		return task, "", pgtype.UUID{}, http.StatusForbidden, "this run is no longer active"
	}
	if task.ChatSessionID.Valid {
		session, err := q.GetChatSessionInWorkspace(ctx, db.GetChatSessionInWorkspaceParams{ID: task.ChatSessionID, WorkspaceID: workspaceID})
		if err == nil && task.ChatInputTaskID.Valid && session.AgentID == task.AgentID && session.CreatorID == task.OriginatorUserID {
			messages, err := q.ListChatInputMessages(ctx, task.ChatInputTaskID)
			if n := len(messages); err == nil && n > 0 && messages[n-1].ChatSessionID == session.ID && !messages[n-1].WakeupID.Valid {
				return task, "chat_message", messages[n-1].ID, 0, ""
			}
		}
	} else if task.TriggerCommentID.Valid {
		comment, err := q.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{ID: task.TriggerCommentID, WorkspaceID: workspaceID})
		if err == nil && !comment.DeletedAt.Valid && comment.IssueID == task.IssueID {
			return task, "comment", comment.ID, 0, ""
		}
	}
	return task, "", pgtype.UUID{}, http.StatusConflict, "this run has no source comment or chat message to attach a proposal to"
}

// validateAgentConfigProposal checks the resulting configuration, kept values included, and returns stored custom_args.
func (h *Handler) validateAgentConfigProposal(r *http.Request, existing db.Agent, c proposedAgentConfig) ([]string, int, string) {
	runtimeID := existing.RuntimeID
	if c.RuntimeID != nil {
		runtimeID, _ = util.ParseUUID(*c.RuntimeID) // an invalid ID matches no runtime
	}
	runtime, err := h.Queries.GetAgentRuntimeForWorkspace(r.Context(), db.GetAgentRuntimeForWorkspaceParams{ID: runtimeID, WorkspaceID: existing.WorkspaceID})
	switch {
	case err != nil:
		return nil, http.StatusBadRequest, "invalid runtime_id"
	case !service.RuntimeAllowsUser(runtime, existing.OwnerID):
		return nil, http.StatusForbidden, "the agent owner cannot use this runtime"
	case runtime.Provider == "qoder_cloud":
		return nil, http.StatusBadRequest, "proposals are not supported for this runtime"
	}
	args, err := h.agentCustomArgs(existing)
	if err != nil {
		return nil, http.StatusInternalServerError, "failed to read existing custom_args"
	}
	if err := agent.ValidateCustomArgs(runtime.Provider, args); c.CustomArgs == nil && err != nil {
		return nil, http.StatusBadRequest, err.Error()
	}
	// Model, effort and tier must be listed for the resulting model in the runtime's reported catalog; "" needs no evidence.
	model, effort, tier := proposedText(existing.Model, c.Model), proposedText(existing.ThinkingLevel, c.ThinkingLevel), proposedText(existing.ServiceTier, c.ServiceTier)
	var entry ModelEntry
	if catalog, _ := h.currentModelCatalog(r.Context(), uuidToString(runtime.ID), runtime.Provider); catalog != nil && model != "" {
		if i := slices.IndexFunc(catalog.Models, func(m ModelEntry) bool { return m.ID == model }); i >= 0 {
			entry = catalog.Models[i]
		}
	}
	switch {
	case model != "" && entry.ID == "":
		return nil, http.StatusBadRequest, fmt.Sprintf("model %q does not fit this runtime's reported models; propose one of them or model \"\" to clear it", model)
	case effort != "" && (entry.Thinking == nil || !slices.ContainsFunc(entry.Thinking.SupportedLevels, func(l ThinkingLevel) bool { return l.Value == effort })):
		return nil, http.StatusBadRequest, fmt.Sprintf("thinking_level %q is not listed for model %q in this runtime's reported models; propose a listed level or thinking_level \"\" to clear it", effort, model)
	case tier != "" && !slices.ContainsFunc(entry.ServiceTiers, func(t ModelServiceTier) bool { return t.ID == tier }):
		return nil, http.StatusBadRequest, fmt.Sprintf("service_tier %q is not listed for model %q in this runtime's reported models; propose a listed tier or service_tier \"\" to clear it", tier, model)
	}
	return args, 0, ""
}

func proposedText(current pgtype.Text, proposed *string) string {
	if proposed != nil {
		return *proposed
	}
	return current.String
}
