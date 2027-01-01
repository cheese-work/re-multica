package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (h *Handler) teamAccess(ctx context.Context, member db.Member) (enabled bool, revision int64, err error) {
	err = h.DB.QueryRow(ctx, `SELECT COALESCE(g.enabled,false), COALESCE(g.revision,0)
FROM member m LEFT JOIN team_connection_access g ON g.member_id=m.id
WHERE m.id=$1 AND m.workspace_id=$2 AND m.user_id=$3`, member.ID, member.WorkspaceID, member.UserID).Scan(&enabled, &revision)
	return
}

// Use only for team connections. Project mapping also requires project management.
func (h *Handler) canManageTeamConnection(ctx context.Context, member db.Member) bool {
	current, err := h.Queries.GetMember(ctx, member.ID)
	if err != nil || current.WorkspaceID != member.WorkspaceID || current.UserID != member.UserID {
		return false
	}
	enabled, _, err := h.teamAccess(ctx, current)
	return err == nil && capability.Can(current.Role, capability.AppConnectionManage, capability.Resource{Visible: true, TeamConnectionGranted: enabled})
}

func (h *Handler) teamConnectionActor(w http.ResponseWriter, r *http.Request) (db.Member, bool) {
	member, _, admin, ok := h.appsMember(w, r)
	if !ok {
		return db.Member{}, false
	}
	if !admin && (!middleware.IsPrimaryLoginSession(r.Context()) || !h.canManageTeamConnection(r.Context(), member)) {
		writeError(w, http.StatusForbidden, "team connection access required")
		return db.Member{}, false
	}
	return member, true
}

// Only offer the setting when it can change the target's access.
func teamGrantTarget(target db.Member) bool {
	return !capability.Can(target.Role, capability.AppConnectionManage, capability.Resource{Visible: true}) &&
		capability.Can(target.Role, capability.AppConnectionManage, capability.Resource{Visible: true, TeamConnectionGranted: true})
}

func (h *Handler) TeamConnectionAccess(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	owner, workspace, _, ok := h.appsMember(w, r)
	if !ok {
		return
	}
	token, _ := sessionTokenFromRequest(r)
	sid := auth.SessionIDFromToken(token)
	if !middleware.IsPrimaryLoginSession(ctx) || sid == "" || !capability.Can(owner.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true}) {
		writeError(w, 403, "a signed-in workspace owner is required")
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "memberId"), "member id")
	if !ok {
		return
	}
	target, err := h.Queries.GetMember(ctx, id)
	if err != nil || target.WorkspaceID != workspace || !teamGrantTarget(target) {
		writeError(w, 404, "member not found")
		return
	}
	enabled, revision, err := h.teamAccess(ctx, target)
	if err != nil {
		writeError(w, 500, "failed to load access")
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]bool{"enabled": enabled})
		return
	}
	var req struct {
		Enabled *bool                `json:"enabled"`
		Proof   *SecondFactorRequest `json:"proof"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.Enabled == nil || (req.Proof != nil && (req.Proof.Method != twoFactorMethodPasskey || !req.Proof.complete())) {
		writeError(w, 400, "invalid access confirmation")
		return
	}
	if !h.requirePasskeysAvailable(w) {
		return
	}
	period, err := readTwoFactorPeriod(ctx, h.Queries, owner.UserID)
	if err != nil {
		writeError(w, 500, "failed to read passkey setup")
		return
	}
	scope := passkeyCeremonyScope{purpose: passkeyCeremonyConfigApproval,
		confirmationBinding: sha256Hex(fmt.Sprintf("team-access:%s:%s:%s:%d:%t:%s:%s", uuidToString(workspace), uuidToString(owner.ID), uuidToString(id), revision, *req.Enabled, sid, uuidToString(period.id)))}
	if req.Proof == nil {
		if user, ok := h.loadLiveUser(w, r, uuidToString(owner.UserID)); ok {
			h.beginPasskeyAssertion(w, r, user, scope)
		}
		return
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, 500, "failed to save access")
		return
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	if lockTwoFactorPeriod(ctx, q, owner.UserID, period) != nil {
		writeError(w, 409, "passkey setup changed")
		return
	}
	if _, err = q.LockWorkspaceForRepoApproval(ctx, workspace); err != nil {
		writeError(w, 409, "workspace unavailable")
		return
	}
	current, err := q.GetMemberForUpdate(ctx, owner.ID)
	if err != nil || current.UserID != owner.UserID || current.WorkspaceID != workspace || !capability.Can(current.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true}) {
		writeError(w, 403, "owner required")
		return
	}
	fresh, err := q.GetMemberForUpdate(ctx, id)
	if err != nil || fresh.WorkspaceID != workspace || fresh.UserID != target.UserID || !teamGrantTarget(fresh) {
		writeError(w, 409, "member changed")
		return
	}
	accepted, err := h.acceptPasskeyWith(ctx, q, owner.UserID, scope, *req.Proof)
	if err != nil || !accepted {
		if err != nil || tx.Commit(ctx) != nil {
			writeError(w, 500, "failed to verify passkey")
		} else {
			writeError(w, 403, "passkey assertion rejected")
		}
		return
	}
	tag, err := tx.Exec(ctx, `INSERT INTO team_connection_access(member_id,enabled,revision)
VALUES ($1,$2,1) ON CONFLICT(member_id) DO UPDATE SET enabled=excluded.enabled,
revision=team_connection_access.revision+1 WHERE team_connection_access.revision=$3`, id, *req.Enabled, revision)
	if err != nil {
		writeError(w, 500, "failed to save access")
		return
	}
	if tag.RowsAffected() != 1 {
		writeError(w, 409, "access changed")
		return
	}
	if tx.Commit(ctx) != nil {
		writeError(w, 500, "failed to save access")
		return
	}
	writeJSON(w, 200, map[string]bool{"enabled": *req.Enabled})
}
