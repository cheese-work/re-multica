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
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/agent"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// platformCredential matches Multica task, daemon, OAuth and personal tokens.
var platformCredential = regexp.MustCompile(`\b(mat|mdt|moa|mor|mul)_[A-Za-z0-9_-]{8,}`)

// proposalWordBreak splits prose into tokens without quotes, brackets or edge dots; internal dots stay.
var proposalWordBreak = regexp.MustCompile(`\.*[^\pL\pN._-]+\.*|^\.+|\.+$`)

// chatProposalSource selects a direct-chat run's newest delivered input message, or
// $3 when it is one of them: the session must be the originator's chat with the
// requester, and the run's owned batch must hold no channel, wakeup or foreign row.
const chatProposalSource = `SELECT m.id FROM agent_task_queue t
JOIN chat_session s ON s.id = t.chat_session_id AND s.workspace_id = $2 AND s.agent_id = t.agent_id AND s.creator_id = t.originator_user_id
JOIN chat_message m ON m.task_id = t.chat_input_task_id AND m.role = 'user' AND m.chat_session_id = s.id
WHERE t.id = $1 AND ($3::uuid IS NULL OR m.id = $3)
  AND NOT EXISTS (SELECT 1 FROM chat_task_supplement c WHERE c.message_id = m.id AND c.status IN ('pending', 'delivering'))
  AND NOT EXISTS (SELECT 1 FROM chat_message x WHERE x.task_id = t.chat_input_task_id AND x.role = 'user'
    AND (x.channel_ingested OR x.wakeup_id IS NOT NULL OR x.chat_session_id <> s.id))
ORDER BY m.created_at DESC, m.id DESC LIMIT 1`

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
	agentProfileInput
	Operation          string    `json:"operation"`
	MaxConcurrentTasks *int32    `json:"max_concurrent_tasks"`
	RuntimeOrder       *[]string `json:"runtime_order"`
	Reason             string    `json:"reason"`
	RequestKey         string    `json:"request_key"`
}

// AgentConfigProposalResponse echoes the stored change set, never current values.
type AgentConfigProposalResponse struct {
	ID         string          `json:"id"`
	Status     string          `json:"status"`
	TaskID     string          `json:"task_id"`
	SourceKind string          `json:"source_kind"`
	SourceID   string          `json:"source_id"`
	Changes    json.RawMessage `json:"changes,omitempty"`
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
	task, sourceKind, sourceID, status, msg := h.agentConfigProposalSource(r, h.Queries, h.DB, target.WorkspaceID, pgtype.UUID{})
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
	if req.Operation == agentModelArgsResendOperation {
		if _, ok := taskSecretCredential(r); !ok {
			writeError(w, http.StatusForbidden, "the original task bearer is required")
			return
		}
		if !h.AgentSecrets.WritesSealed() {
			writeError(w, http.StatusServiceUnavailable, "sealed argument storage is unavailable")
			return
		}
	}
	changes, _ := json.Marshal(req.proposedAgentConfig)
	inputValues := []any{uuidToString(target.ID), json.RawMessage(changes), req.Reason}
	var generation string
	var requestedOrder []pgtype.UUID
	var profile agentProfile
	if isAgentSettingsApproval(req.Operation) {
		generation = configApprovalGeneration()
		if generation == "" {
			http.NotFound(w, r)
			return
		}
		principal, _ := middleware.PrincipalFromContext(r.Context())
		if principal.CredentialType != middleware.CredentialTaskToken || !canProposeAgentSettings(r.Context(), h.Queries, target, task.OriginatorUserID) {
			writeError(w, http.StatusForbidden, "the run originator cannot manage this agent")
			return
		}
		if !h.requireTaskVisible(w, r, uuidToString(target.WorkspaceID), task, http.StatusNotFound, "proposal source not found") {
			return
		}
		requested := any(json.RawMessage(changes))
		if req.Operation == agentTaskCapOperation {
			changes, _ = json.Marshal(agentTaskCapChange{Before: target.MaxConcurrentTasks, MaxConcurrentTasks: req.MaxConcurrentTasks})
			requested = req.MaxConcurrentTasks
		}
		if req.Operation == agentRuntimeOrderOperation {
			requestedOrder, err = parseRuntimeOrderIDs(*req.RuntimeOrder)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			requested = requestedOrder
		}
		if req.Operation == agentProfileOperation {
			profile, err = req.agentProfileInput.normalize()
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			if profile.includesCredential() {
				writeError(w, http.StatusBadRequest, "proposals must not contain credentials")
				return
			}
			requested = profile
		}
		inputValues = []any{req.Operation, uuidToString(target.ID), requested, req.Reason}
	}
	input, _ := json.Marshal(inputValues)
	digest := sha256Hex(string(input))
	if req.Operation == agentModelArgsResendOperation {
		digest = agentSecretRequestDigest(r, target.ID, req)
	}
	p := db.CreateAgentConfigProposalParams{WorkspaceID: target.WorkspaceID, TargetAgentID: target.ID, RequesterAgentID: task.AgentID,
		TaskID: task.ID, SourceKind: sourceKind, SourceID: sourceID, RequestKey: cmp.Or(req.RequestKey, "auto:"+digest),
		InputDigest: digest, Changes: changes, Reason: req.Reason}
	// A retry gets its saved proposal back even if the agent has changed since.
	row, err := h.Queries.GetAgentConfigProposalByRequestKey(r.Context(), db.GetAgentConfigProposalByRequestKeyParams{
		WorkspaceID: p.WorkspaceID, TaskID: p.TaskID, RequestKey: p.RequestKey})
	code := http.StatusOK
	if err == nil {
		// A retry returns its proposal only while the bound source still belongs to this run.
		if _, kind, id, st, _ := h.agentConfigProposalSource(r, h.Queries, h.DB, target.WorkspaceID, row.SourceID); st != 0 || kind != row.SourceKind || id != row.SourceID {
			writeError(w, http.StatusConflict, "this proposal's source no longer belongs to this run")
			return
		}
	} else {
		if isAgentSettingsApproval(req.Operation) {
			p.Operation = pgtype.Text{String: req.Operation, Valid: true}
			p.ApprovalGeneration = pgtype.Text{String: generation, Valid: true}
			p.ExpiresAt = pgtype.Timestamptz{Time: time.Now().Add(24 * time.Hour), Valid: true}
		}
		if req.Operation == agentTaskCapOperation {
			p.BeforeHash = agentTaskCapRevision(target)
		} else if req.Operation == agentProfileOperation {
			before, err := readAgentProfile(target)
			if err != nil || before.includesCredential() {
				writeError(w, http.StatusConflict, "the current agent profile cannot be included in a proposal")
				return
			}
			p.Changes, _ = json.Marshal(agentProfileChange{Before: before, After: profile})
			p.BeforeHash = agentProfileRevision(target, before)
		} else if req.Operation == agentRuntimeOrderOperation {
			preview, current, err := h.runtimeOrderApprovalState(r.Context(), h.Queries, target, requestedOrder, task.OriginatorUserID, pgtype.UUID{})
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			p.Changes, _ = json.Marshal(preview)
			p.BeforeHash = current
		} else {
			state, code, message := h.validateAgentConfigProposal(r, h.Queries, target, req.proposedAgentConfig, nil)
			if code != 0 {
				if isAgentModelApproval(req.Operation) && (strings.HasPrefix(message, "thinking_level ") || strings.HasPrefix(message, "service_tier ")) {
					message = "the current thinking level or service tier does not fit this model; choose a compatible model or update the override in Agent Settings, then propose again"
				}
				writeError(w, code, message)
				return
			}
			if isAgentModelApproval(req.Operation) {
				preview := modelArgsPreview(target, req.proposedAgentConfig, state)
				if req.Operation == agentModelArgsResendOperation {
					if err := agent.ValidateCustomArgs(state.Runtime.Provider, *req.CustomArgs); err != nil {
						writeError(w, http.StatusBadRequest, "the runtime does not allow the requested argument")
						return
					}
					preview.CustomArgs = nil
					preview.SecretArgument = "--api-key"
				}
				p.Changes, _ = json.Marshal(preview)
				p.BeforeHash = agentModelArgsRevision(target, state)
			} else {
				before, _ := json.Marshal([]any{uuidToString(target.ID), uuidToString(target.OwnerID), target.UpdatedAt.Time.UTC().Format(time.RFC3339Nano),
					uuidToString(target.RuntimeID), target.Model.String, target.ThinkingLevel.String, target.ServiceTier.String, state.Args})
				p.BeforeHash = sha256Hex(string(before))
			}
		}
		row, code, status, msg = h.saveAgentConfigProposal(r, p)
		if status != 0 {
			writeError(w, status, msg)
			return
		}
	}
	if row.InputDigest != digest {
		writeError(w, http.StatusConflict, "request_key was already used for a different proposal in this run")
		return
	}
	if row.Operation.String == agentProfileOperation {
		row.Changes = nil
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
	task, kind, id, status, msg := h.agentConfigProposalSource(r, q, tx, p.WorkspaceID, p.SourceID)
	if status != 0 {
		return row, 0, status, msg
	} else if kind != p.SourceKind || id != p.SourceID {
		return row, 0, http.StatusConflict, "this run's source changed; propose again"
	}
	if (p.Operation.String == workspaceRepoAddOperation || p.Operation.String == workspaceSettingsOperation || p.Operation.String == machinePauseOperation) && !canProposeWorkspaceRepo(ctx, q, p.WorkspaceID, task.OriginatorUserID) {
		return row, 0, http.StatusForbidden, "the run originator cannot read workspace repositories"
	}
	if p.Operation.String == agentProfileOperation {
		target, err := q.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: p.TargetAgentID, WorkspaceID: p.WorkspaceID})
		if err != nil || !canProposeAgentSettings(ctx, q, target, task.OriginatorUserID) {
			return row, 0, http.StatusForbidden, "the run originator cannot manage this agent"
		}
	}
	code := http.StatusCreated
	row, err = q.CreateAgentConfigProposal(ctx, p)
	if errors.Is(err, pgx.ErrNoRows) {
		code = http.StatusOK
		row, err = q.GetAgentConfigProposalByRequestKey(ctx, db.GetAgentConfigProposalByRequestKeyParams{
			WorkspaceID: p.WorkspaceID, TaskID: p.TaskID, RequestKey: p.RequestKey,
		})
	}
	var notices inbox.Deferred
	if err == nil && code == http.StatusCreated && workspaceSettingsReviewEnabled() && requiresWorkspaceSettingsReview(row) {
		_, err = tx.Exec(ctx, "UPDATE agent_config_proposal SET review_next_at=now() WHERE id=$1", row.ID)
	}
	if err == nil && code == http.StatusCreated && (p.Operation.String == agentProfileOperation ||
		p.Operation.String == workspaceRepoAddOperation || p.Operation.String == machinePauseOperation ||
		(p.Operation.String == workspaceSettingsOperation && providerBrakeOnly(p.Changes))) {
		err = deliverConfigApproval(ctx, q, &notices, row, task)
	}
	if err != nil || tx.Commit(ctx) != nil {
		return row, 0, http.StatusInternalServerError, "failed to save proposal"
	}
	notices.Flush(h.Bus)
	return row, code, 0, ""
}

// decodeAgentConfigProposal accepts one object of exact, unique, non-null fields.
func decodeAgentConfigProposal(body io.Reader) (agentConfigProposalRequest, error) {
	var req agentConfigProposalRequest
	raw, err := decodeConfigProposalObject(body, "runtime_id", "model", "thinking_level", "service_tier", "custom_args", "reason", "request_key", "operation", "max_concurrent_tasks", "runtime_order", "description", "conversation_starters")
	if err != nil {
		return req, err
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return req, errors.New("invalid request body")
	}
	c := req.proposedAgentConfig
	req.Reason = strings.TrimSpace(req.Reason)
	switch {
	case (req.Operation == agentProfileOperation || req.agentProfileInput.hasFields()) &&
		(req.Operation != agentProfileOperation || c != (proposedAgentConfig{}) || req.MaxConcurrentTasks != nil || req.RuntimeOrder != nil):
		return req, errors.New("the profile operation accepts only description and conversation_starters")
	case (req.Operation == agentRuntimeOrderOperation || req.RuntimeOrder != nil) &&
		(req.Operation != agentRuntimeOrderOperation || req.RuntimeOrder == nil || c != (proposedAgentConfig{}) || req.MaxConcurrentTasks != nil):
		return req, errors.New("the runtime order operation accepts only runtime_order")
	case req.Operation == "" && req.MaxConcurrentTasks == nil && c == (proposedAgentConfig{}):
		return req, errors.New("propose at least one of runtime_id, model, thinking_level, service_tier or custom_args")
	case req.Operation != "" && !isAgentSettingsApproval(req.Operation):
		return req, errors.New("unsupported configuration proposal operation")
	case (req.Operation == agentTaskCapOperation || req.MaxConcurrentTasks != nil) &&
		(req.Operation != agentTaskCapOperation || req.MaxConcurrentTasks == nil || c != (proposedAgentConfig{})):
		return req, errors.New("the task cap operation accepts only max_concurrent_tasks")
	case req.Operation == agentModelArgsOperation && !agentModelArgsOnly(c):
		return req, errors.New("the agent model operation accepts only model or clearing custom_args with []")
	case req.Reason == "" || utf8.RuneCountInString(req.Reason) > 500:
		return req, errors.New("reason is required and must be 500 characters or fewer")
	case len(req.RequestKey) > 128:
		return req, errors.New("request_key must be 128 characters or fewer")
	case req.Operation == agentModelArgsResendOperation && !validAgentSecretRequest(req):
		return req, errors.New("secret resend accepts only one --api-key=value argument and an optional model; omit the secret from other fields")
	case req.Operation != agentModelArgsResendOperation && c.CustomArgs != nil && len(*c.CustomArgs) > 0:
		return req, errors.New("custom_args can only be cleared with []; no approved argument list exists to propose")
	}
	for _, v := range []*string{&req.Reason, &req.RequestKey, c.RuntimeID, c.Model, c.ThinkingLevel, c.ServiceTier} {
		if v == nil {
			continue
		}
		if configProposalHasCredential(*v) {
			return req, errors.New("proposals must not contain credentials")
		}
	}
	if req.MaxConcurrentTasks != nil {
		return req, validateAgentMaxConcurrentTasks(*req.MaxConcurrentTasks)
	}
	return req, nil
}

func configProposalHasCredential(value string) bool {
	_, masked := agentsecret.MaskArgs(append(strings.Fields(value), proposalWordBreak.Split(value, -1)...))
	return masked || platformCredential.MatchString(value) || strings.Contains(value, agentsecret.ArgMask)
}

func decodeConfigProposalObject(body io.Reader, allowed ...string) ([]byte, error) {
	limited := &io.LimitedReader{R: body, N: 64<<10 + 1}
	dec := json.NewDecoder(limited)
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("request body must be a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		tok, err := dec.Token()
		key, _ := tok.(string)
		var value json.RawMessage
		if err != nil || dec.Decode(&value) != nil {
			return nil, errors.New("invalid request body")
		}
		switch {
		case !slices.Contains(allowed, key):
			return nil, fmt.Errorf("unknown field %q", key)
		case fields[key] != nil:
			return nil, fmt.Errorf("duplicate field %q", key)
		case bytes.Equal(value, []byte("null")):
			return nil, fmt.Errorf("%s must not be null; omit it to keep the current value", key)
		}
		fields[key] = value
	}
	normalized, _ := json.Marshal(fields)
	if _, err := dec.Token(); err != nil {
		return nil, errors.New("invalid request body")
	}
	if _, err := dec.Token(); err != io.EOF || limited.N == 0 {
		return nil, errors.New("request body must hold exactly one JSON object of at most 64 KiB")
	}
	return normalized, nil
}

// agentConfigProposalSource reads the active run and its source from server
// records: an issue run's trigger comment, or a direct-chat run's delivered input
// (the newest, or chatMessage when valid; see chatProposalSource).
func (h *Handler) agentConfigProposalSource(r *http.Request, q *db.Queries, x dbExecutor, workspaceID, chatMessage pgtype.UUID) (db.AgentTaskQueue, string, pgtype.UUID, int, string) {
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
		var id pgtype.UUID
		if err := x.QueryRow(ctx, chatProposalSource, task.ID, workspaceID, chatMessage).Scan(&id); err == nil {
			return task, "chat_message", id, 0, ""
		}
	} else if task.TriggerCommentID.Valid {
		comment, err := q.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{ID: task.TriggerCommentID, WorkspaceID: workspaceID})
		if err == nil && !comment.DeletedAt.Valid && comment.IssueID == task.IssueID {
			return task, "comment", comment.ID, 0, ""
		}
	}
	return task, "", pgtype.UUID{}, http.StatusConflict, "this run has no source comment or chat message to attach a proposal to"
}

type agentConfigProposalState struct {
	Args    []string
	Runtime db.AgentRuntime
	Models  []ModelEntry
}

// validateAgentConfigProposal checks the resulting configuration, including kept values.
func (h *Handler) validateAgentConfigProposal(r *http.Request, q *db.Queries, existing db.Agent, c proposedAgentConfig, observed *agentApprovalCatalog) (agentConfigProposalState, int, string) {
	runtimeID := existing.RuntimeID
	if c.RuntimeID != nil {
		runtimeID, _ = util.ParseUUID(*c.RuntimeID) // an invalid ID matches no runtime
	}
	runtime, err := q.GetAgentRuntimeForWorkspace(r.Context(), db.GetAgentRuntimeForWorkspaceParams{ID: runtimeID, WorkspaceID: existing.WorkspaceID})
	switch {
	case err != nil:
		return agentConfigProposalState{}, http.StatusBadRequest, "invalid runtime_id"
	case !service.RuntimeAllowsUser(runtime, existing.OwnerID):
		return agentConfigProposalState{}, http.StatusForbidden, "the agent owner cannot use this runtime"
	case runtime.Provider == "qoder_cloud":
		return agentConfigProposalState{}, http.StatusBadRequest, "proposals are not supported for this runtime"
	}
	args, err := h.runtimeArgs(r.Context(), q, existing, runtimeID)
	if err != nil {
		return agentConfigProposalState{}, http.StatusInternalServerError, "failed to read existing custom_args"
	}
	if err := agent.ValidateCustomArgs(runtime.Provider, args); c.CustomArgs == nil && err != nil {
		return agentConfigProposalState{}, http.StatusBadRequest, err.Error()
	}
	// Model, effort and tier must be listed for the resulting model in the runtime's reported catalog; "" needs no evidence.
	model, effort, tier := proposedText(existing.Model, c.Model), proposedText(existing.ThinkingLevel, c.ThinkingLevel), proposedText(existing.ServiceTier, c.ServiceTier)
	var models []ModelEntry
	if observed != nil {
		if observed.runtimeID != runtime.ID || observed.provider != runtime.Provider {
			return agentConfigProposalState{}, http.StatusConflict, "the agent runtime changed"
		}
		models = observed.models
	} else if catalog, _ := h.currentModelCatalog(r.Context(), uuidToString(runtime.ID), runtime.Provider); catalog != nil {
		models = catalog.Models
	}
	var entry ModelEntry
	if i := slices.IndexFunc(models, func(m ModelEntry) bool { return model != "" && m.ID == model }); i >= 0 {
		entry = models[i]
	}
	// Codex standard routing ("default") is a CLI capability every entry carries, never a listed tier.
	standard := runtime.Provider == "codex" && tier == "default"
	switch {
	case model != "" && entry.ID == "":
		return agentConfigProposalState{}, http.StatusBadRequest, fmt.Sprintf("model %q does not fit this runtime's reported models; propose one of them or model \"\" to clear it", model)
	case effort != "" && (entry.Thinking == nil || !slices.ContainsFunc(entry.Thinking.SupportedLevels, func(l ThinkingLevel) bool { return l.Value == effort })):
		return agentConfigProposalState{}, http.StatusBadRequest, fmt.Sprintf("thinking_level %q is not listed for model %q in this runtime's reported models; propose a listed level or thinking_level \"\" to clear it", effort, model)
	case standard && !slices.ContainsFunc(models, func(m ModelEntry) bool { return m.SupportsExplicitStandardServiceTier }),
		!standard && tier != "" && !slices.ContainsFunc(entry.ServiceTiers, func(t ModelServiceTier) bool { return t.ID == tier }):
		return agentConfigProposalState{}, http.StatusBadRequest, fmt.Sprintf("service_tier %q is not listed for model %q in this runtime's reported models; propose a listed tier or service_tier \"\" to clear it", tier, model)
	}
	return agentConfigProposalState{Args: args, Runtime: runtime, Models: models}, 0, ""
}

func proposedText(current pgtype.Text, proposed *string) string {
	if proposed != nil {
		return *proposed
	}
	return current.String
}
