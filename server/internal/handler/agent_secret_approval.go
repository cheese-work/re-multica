package handler

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	agentModelArgsResendOperation = "agent.model-args.resend.v1"
	configApprovalAwaitingCaller  = "approved_awaiting_caller"
)

func validAgentSecretRequest(req agentConfigProposalRequest) bool {
	c := req.proposedAgentConfig
	if c.RuntimeID != nil || c.ThinkingLevel != nil || c.ServiceTier != nil || c.CustomArgs == nil || len(*c.CustomArgs) != 1 {
		return false
	}
	value, ok := strings.CutPrefix((*c.CustomArgs)[0], "--api-key=")
	if !ok || value == "" || strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	return !strings.Contains(req.Reason, value) && !strings.Contains(req.RequestKey, value) &&
		(c.Model == nil || !strings.Contains(*c.Model, value))
}

func taskSecretCredential(r *http.Request) (middleware.Principal, bool) {
	p, ok := middleware.PrincipalFromContext(r.Context())
	return p, ok && p.CredentialType == middleware.CredentialTaskToken &&
		strings.HasPrefix(r.Header.Get("Authorization"), "Bearer mat_")
}

func agentSecretRequestDigest(r *http.Request, target pgtype.UUID, req agentConfigProposalRequest) string {
	token, _ := sessionTokenFromRequest(r)
	input, _ := json.Marshal([]any{req.Operation, target, req.proposedAgentConfig, req.Reason, req.RequestKey, auth.HashToken(token)})
	mac := hmac.New(sha256.New, auth.JWTSecret())
	mac.Write(input)
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *Handler) ResendAgentSecretApproval(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	principal, ok := taskSecretCredential(r)
	if !ok {
		writeError(w, http.StatusForbidden, "the original task bearer is required")
		return
	}
	generation := strings.TrimSpace(os.Getenv("MULTICA_CONFIG_APPROVAL_GENERATION"))
	if generation == "" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	lookup := db.GetConfigApprovalParams{ID: parseUUIDOrInvalid(chi.URLParam(r, "proposalId")), WorkspaceID: parseUUIDOrInvalid(workspaceIDFromURL(r, "id"))}
	locator, err := h.Queries.GetConfigApproval(ctx, lookup)
	if err != nil || locator.Operation.String != agentModelArgsResendOperation ||
		uuidToString(locator.TaskID) != principal.TaskID || uuidToString(locator.RequesterAgentID) != principal.AgentID {
		writeError(w, http.StatusNotFound, "configuration proposal not found")
		return
	}
	req, err := decodeAgentConfigProposal(r.Body)
	if err != nil || req.Operation != agentModelArgsResendOperation {
		writeError(w, http.StatusBadRequest, "resend the original secret proposal body")
		return
	}
	digest := agentSecretRequestDigest(r, locator.TargetAgentID, req)
	if !hmac.Equal([]byte(digest), []byte(locator.InputDigest)) ||
		(locator.Status != configApprovalAwaitingCaller && locator.Status != "applied") {
		writeError(w, http.StatusConflict, "the request does not match an approved proposal")
		return
	}
	var catalog *agentApprovalCatalog
	if locator.Status == configApprovalAwaitingCaller {
		catalog = h.readAgentApprovalCatalog(ctx, locator)
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start the approval transaction")
		return
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	stale := func() { writeError(w, http.StatusConflict, "approval is no longer current; propose again") }
	if !locator.ApprovalPeriodID.Valid || lockTwoFactorPeriod(ctx, q, locator.ApprovedBy, twoFactorPeriod{id: locator.ApprovalPeriodID}) != nil {
		stale()
		return
	}
	target, err := q.GetAgentForUpdate(ctx, locator.TargetAgentID)
	if err != nil || target.WorkspaceID != lookup.WorkspaceID {
		stale()
		return
	}
	if _, err := q.LockWorkspaceForRepoApproval(ctx, lookup.WorkspaceID); err != nil {
		stale()
		return
	}
	member, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{WorkspaceID: lookup.WorkspaceID, UserID: locator.ApprovedBy})
	if err == nil {
		member, err = q.GetMemberForUpdate(ctx, member.ID)
	}
	if err != nil || !capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true}) {
		stale()
		return
	}
	p, err := q.GetConfigApproval(ctx, lookup)
	if err != nil || p.InputDigest != locator.InputDigest || p.ApprovedBy != locator.ApprovedBy || p.ApprovalPeriodID != locator.ApprovalPeriodID ||
		lockConfigApprovalSource(ctx, tx, p) != nil {
		stale()
		return
	}
	task, ok := reviewConfigApprovalSource(w, r, q, tx, p, member, true, "configuration proposal not found")
	if !ok {
		return
	}
	token, _ := sessionTokenFromRequest(r)
	var active int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM task_token WHERE token_hash = $1 AND task_id = $2 AND
		workspace_id = $3 AND agent_id = $4 AND user_id = $5 AND purpose = 'standard'
		AND expires_at > clock_timestamp() FOR SHARE NOWAIT`, auth.HashToken(token), task.ID,
		p.WorkspaceID, p.RequesterAgentID, parseUUIDOrInvalid(principal.UserID)).Scan(&active); err != nil ||
		(task.Status != "running" && task.Status != "dispatched") || !canProposeAgentSettings(ctx, q, target, task.OriginatorUserID) {
		stale()
		return
	}
	if p.Status == "applied" {
		writeRecoveredAgentContinuationReceipt(w, r, q, p, task)
		return
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM agent_runtime WHERE id = $1 AND workspace_id = $2 FOR SHARE NOWAIT`, target.RuntimeID, target.WorkspaceID); err != nil {
		stale()
		return
	}
	settings, ok := h.validateAgentSettingsApproval(w, r, q, p, target, task, generation, catalog, req.CustomArgs)
	if ok {
		h.applyApprovedAgentSettings(w, r, tx, q, p, member, target, settings, task)
	}
}

func writeAgentSecretAwaitingReceipt(w http.ResponseWriter, p db.AgentConfigProposal, task db.AgentTaskQueue, code int) {
	w.Header().Set("Cache-Control", "no-store")
	status := p.Status
	if !p.ExpiresAt.Time.After(time.Now()) || (task.Status != "running" && task.Status != "dispatched") {
		status = "expired"
	}
	writeJSON(w, code, map[string]any{"id": uuidToString(p.ID), "status": status, "operation": p.Operation.String,
		"target_agent_id": uuidToString(p.TargetAgentID), "changes": json.RawMessage(p.Changes), "expires_at": p.ExpiresAt.Time})
}

func writeRecoveredAgentContinuationReceipt(w http.ResponseWriter, r *http.Request, q *db.Queries, p db.AgentConfigProposal, task db.AgentTaskQueue) {
	next, err := readConfigContinuation(r.Context(), q, p, task)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read approval continuation")
		return
	}
	writeAgentSettingsReceipt(w, p, &next)
}
