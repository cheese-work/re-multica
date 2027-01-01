package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var jobRoleKey = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

type jobRoleHolder struct {
	MemberID pgtype.UUID `json:"member_id"`
	UserID   pgtype.UUID `json:"user_id"`
	Name     string      `json:"name"`
	Source   string      `json:"source,omitempty"`
	Backup   bool        `json:"backup,omitempty"`
}

func (h *Handler) ReadJobRoles(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	member, _ := ctxMember(ctx)
	key := chi.URLParam(r, "roleKey")
	action := r.URL.Query().Get("action")
	if key != "" && !roleAllowed(action, "ask", "notify", "handover", "approve") {
		writeError(w, http.StatusBadRequest, "action must be ask, notify, handover, or approve")
		return
	}
	roles, err := h.Queries.ListJobRoles(ctx, db.ListJobRolesParams{WorkspaceID: member.WorkspaceID, Key: key})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read job roles")
		return
	}
	if key == "" {
		directory := make([]map[string]any, 0, len(roles))
		for _, role := range roles {
			directory = append(directory, map[string]any{"id": role.ID, "key": role.Key, "name": role.Name, "holders": json.RawMessage(role.Holders)})
		}
		writeJSON(w, http.StatusOK, directory)
		return
	}
	if len(roles) == 0 {
		writeError(w, http.StatusNotFound, "job role not found")
		return
	}
	var holders []jobRoleHolder
	if err := json.Unmarshal(roles[0].Holders, &holders); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read job role holders")
		return
	}
	via := "holders"
	if len(holders) > 0 && holders[0].Backup {
		if len(holders) == 1 {
			via = "backup"
		} else {
			holders = holders[1:]
		}
	}
	if len(holders) == 0 {
		if action == "approve" {
			writeError(w, http.StatusConflict, "no job role holder or backup can be resolved for approval")
			return
		}
		owner, err := h.Queries.JobRoleFallbackOwner(ctx, member.WorkspaceID)
		if err != nil {
			writeError(w, http.StatusConflict, "job role is empty and no workspace owner could be resolved")
			return
		}
		holders, via = []jobRoleHolder{{MemberID: owner.MemberID, UserID: owner.UserID, Name: owner.Name}}, "owner"
	}
	writeJSON(w, http.StatusOK, map[string]any{"via": via, "recipients": holders})
}

func (h *Handler) PutJobRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	member, _ := ctxMember(ctx)
	key := chi.URLParam(r, "roleKey")
	var req struct {
		Name      string        `json:"name"`
		HolderIDs []pgtype.UUID `json:"holder_ids"`
		BackupID  pgtype.UUID   `json:"backup_id"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || !jobRoleKey.MatchString(key) || strings.TrimSpace(req.Name) == "" || len(req.Name) > 128 {
		writeError(w, http.StatusBadRequest, "a valid job role key and name are required")
		return
	}
	if req.HolderIDs == nil {
		writeError(w, http.StatusBadRequest, "holder_ids must be an array")
		return
	}
	if req.BackupID.Valid {
		req.HolderIDs = append(req.HolderIDs, req.BackupID)
	}
	id, status := h.saveJobRole(ctx, member.WorkspaceID, key, strings.TrimSpace(req.Name), req.HolderIDs, req.BackupID)
	switch status {
	case http.StatusOK:
		writeJSON(w, status, map[string]any{"id": id, "key": key})
	case http.StatusBadRequest:
		writeError(w, status, "holders and backup must be distinct non-guest workspace members")
	default:
		writeError(w, status, "failed to save job role")
	}
}

func (h *Handler) saveJobRole(ctx context.Context, ws pgtype.UUID, key, name string, ids []pgtype.UUID, backup pgtype.UUID) (pgtype.UUID, int) {
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return pgtype.UUID{}, http.StatusInternalServerError
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	if _, err := q.LockWorkspaceForChatSessionCreate(ctx, ws); err != nil {
		return pgtype.UUID{}, http.StatusInternalServerError
	}
	if err := q.LockJobRoles(ctx, ws); err != nil {
		return pgtype.UUID{}, http.StatusInternalServerError
	}
	id, err := q.PutJobRole(ctx, db.PutJobRoleParams{WorkspaceID: ws, Key: key, Name: name})
	if err != nil {
		return pgtype.UUID{}, http.StatusInternalServerError
	}
	count, err := q.InsertJobRoleHolders(ctx, db.InsertJobRoleHoldersParams{RoleID: id, WorkspaceID: ws, MemberIds: ids, BackupID: backup})
	if err != nil {
		return pgtype.UUID{}, http.StatusInternalServerError
	}
	if count != int64(len(ids)) {
		return pgtype.UUID{}, http.StatusBadRequest
	}
	if err := tx.Commit(ctx); err != nil {
		return pgtype.UUID{}, http.StatusInternalServerError
	}
	return id, http.StatusOK
}

func (h *Handler) jobRoleContext(ctx context.Context, workspaceID pgtype.UUID) string {
	roles, err := h.Queries.ListJobRoles(ctx, db.ListJobRolesParams{WorkspaceID: workspaceID})
	if err != nil || len(roles) == 0 {
		return ""
	}
	var directory strings.Builder
	directory.WriteString("\n\nJob role directory:")
	for _, role := range roles {
		fmt.Fprintf(&directory, "\n- %q (%s)", role.Name, role.Key)
		var holders []jobRoleHolder
		if json.Unmarshal(role.Holders, &holders) == nil {
			backupIndex := -1
			for i, holder := range holders {
				if holder.Backup {
					backupIndex = i
					continue
				}
				fmt.Fprintf(&directory, "\n  - %q", holder.Name)
			}
			if backupIndex >= 0 {
				fmt.Fprintf(&directory, "\n  - %q (backup)", holders[backupIndex].Name)
			}
		}
	}
	return directory.String()
}
