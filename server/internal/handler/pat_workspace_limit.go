package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (h *Handler) ChangePersonalAccessTokenWorkspaceLimit(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireSessionMintingUser(w, r)
	if !ok {
		return
	}

	var req struct {
		WorkspaceID string   `json:"workspace_id"`
		TokenIDs    []string `json:"token_ids"`
		Undo        bool     `json:"undo"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || len(req.TokenIDs) == 0 {
		writeError(w, http.StatusBadRequest, "workspace_id and token_ids are required")
		return
	}
	workspaceID, ok := parseUUIDOrBadRequest(w, req.WorkspaceID, "workspace_id")
	if !ok {
		return
	}
	tokenIDs, ok := parseUUIDSliceOrBadRequest(w, req.TokenIDs, "token_ids")
	if !ok {
		return
	}
	ctx := r.Context()
	ownerID := parseUUID(userID)
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to change token workspace limit")
		return
	}
	defer tx.Rollback(ctx)
	queries := h.Queries.WithTx(tx)
	if _, err := queries.LockActiveMember(ctx, db.LockActiveMemberParams{
		UserID: ownerID, WorkspaceID: workspaceID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusForbidden, "you are not a member of the requested workspace")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to verify workspace membership")
		return
	}
	if _, err := queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		UserID: ownerID, WorkspaceID: workspaceID,
	}); errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusForbidden, "you are not a member of the requested workspace")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to verify workspace membership")
		return
	}
	hashes, err := queries.ChangePersonalAccessTokenWorkspaceLimit(ctx, db.ChangePersonalAccessTokenWorkspaceLimitParams{
		OwnerID: ownerID, TargetWorkspace: workspaceID, TokenIds: tokenIDs, Undo: req.Undo,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to change token workspace limit")
		return
	}
	if len(hashes) != len(tokenIDs) {
		writeError(w, http.StatusConflict, "some tokens are no longer eligible. Refresh the list and try again.")
		return
	}

	for _, hash := range hashes {
		if err := h.PATCache.BlockRefill(ctx, hash); err != nil {
			writeError(w, http.StatusServiceUnavailable, "failed to refresh token access. Try again.")
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to change token workspace limit")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
