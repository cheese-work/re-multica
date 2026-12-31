package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type instanceEmail struct {
	h         *Handler
	workspace pgtype.UUID
}

func (h *Handler) InstanceEmail(workspace string) *instanceEmail {
	id, err := util.ParseUUID(workspace)
	e := &instanceEmail{h: h, workspace: id}
	if err == nil && id.Valid {
		h.EmailService.SetEmailSettings(func(ctx context.Context) (service.SavedEmailSettings, error) {
			return readInstanceEmail(ctx, h.DB)
		}, func(ctx context.Context, version int64) error {
			_, err := h.DB.Exec(ctx, `UPDATE instance_email_revision SET fallback=true WHERE version=$1`, version)
			return err
		})
	}
	return e
}

func readInstanceEmail(ctx context.Context, q dbExecutor) (v service.SavedEmailSettings, err error) {
	err = q.QueryRow(ctx, `SELECT settings,version,fallback FROM instance_email_revision ORDER BY version DESC LIMIT 1`).Scan(&v.EmailSettings, &v.Version, &v.Fallback)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return
}

func (e *instanceEmail) owner(r *http.Request) (db.Member, bool) {
	ctx, uid := r.Context(), requestUserID(r)
	if uid == "" || !e.workspace.Valid || !middleware.IsPrimaryLoginSession(ctx) || isMachineCredentialActor(r) || middleware.IsPersonalAccessToken(ctx) {
		return db.Member{}, false
	}
	member, err := e.h.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{UserID: parseUUID(uid), WorkspaceID: e.workspace})
	return member, err == nil && canManageInstanceEmail(member)
}

func (e *instanceEmail) Get(w http.ResponseWriter, r *http.Request) {
	member, ok := e.owner(r)
	if !ok {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	ctx := r.Context()
	v, err := readInstanceEmail(ctx, e.h.DB)
	if err != nil {
		writeError(w, 500, "could not load email settings")
		return
	}
	keys, err := e.h.listPasskeys(ctx, member.UserID)
	if err != nil {
		writeError(w, 500, "could not load passkeys")
		return
	}
	var history json.RawMessage
	err = e.h.DB.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(revision) ORDER BY revision.at DESC), '[]')
   FROM (SELECT settings, COALESCE(actor_email, '') AS actor, changed_at AS at
      FROM instance_email_revision ORDER BY version DESC LIMIT 20) revision`).Scan(&history)
	if err != nil {
		writeError(w, 500, "could not load email history")
		return
	}
	writeJSON(w, 200, map[string]any{"saved": v, "defaults": e.h.EmailService.EmailDefaults(), "can_save": e.h.Passkeys != nil && len(keys) > 0, "history": history})
}

type emailSettingsRequest struct {
	Settings service.EmailSettings `json:"settings"`
	Version  int64                 `json:"version"`
	Kind     string                `json:"kind"`
	Proof    *SecondFactorRequest  `json:"proof"`
}

func (e *instanceEmail) Preview(w http.ResponseWriter, r *http.Request) { e.action(w, r, "preview") }
func (e *instanceEmail) Test(w http.ResponseWriter, r *http.Request)    { e.action(w, r, "test") }
func (e *instanceEmail) Confirm(w http.ResponseWriter, r *http.Request) { e.action(w, r, "confirm") }

func (e *instanceEmail) action(w http.ResponseWriter, r *http.Request, action string) {
	member, ok := e.owner(r)
	if !ok {
		writeError(w, http.StatusForbidden, "only an operator workspace owner can manage email")
		return
	}
	var req emailSettingsRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	if dec.Decode(&req) != nil {
		writeError(w, 400, "invalid email settings")
		return
	}
	if err := req.Settings.Validate(); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	ctx := r.Context()
	svc := e.h.EmailService
	if action == "preview" {
		subject, body := svc.PreviewEmail(req.Settings, req.Kind)
		writeJSON(w, 200, map[string]string{"subject": subject, "html": body})
		return
	}
	user, ok := e.h.loadLiveUser(w, r, uuidToString(member.UserID))
	if !ok {
		return
	}
	if action == "test" {
		var attempt pgtype.UUID
		err := e.h.DB.QueryRow(ctx, `INSERT INTO instance_email_test (actor_id,sender,version,attempt)
            SELECT id, $2, $3, gen_random_uuid() FROM "user"
            WHERE id=$1 AND deleted_at IS NULL FOR KEY SHARE
            ON CONFLICT (actor_id) DO UPDATE
            SET sender=EXCLUDED.sender,version=EXCLUDED.version,attempt=EXCLUDED.attempt,accepted_at=NULL
            RETURNING attempt`, member.UserID, svc.SettingsSender(req.Settings), req.Version).Scan(&attempt)
		if err != nil {
			writeError(w, 500, "could not start test delivery")
			return
		}
		if err := svc.TestEmail(user.Email, req.Settings, req.Kind); err != nil {
			writeError(w, 422, "mail server did not accept the test message")
			return
		}
		updated, err := e.h.DB.Exec(ctx, `UPDATE instance_email_test SET accepted_at=now() WHERE actor_id=$1 AND attempt=$2`, member.UserID, attempt)
		if err != nil {
			writeError(w, 500, "could not record accepted test")
			return
		}
		if updated.RowsAffected() == 0 {
			writeError(w, 409, "another test superseded this one")
			return
		}
		w.WriteHeader(204)
		return
	}
	e.save(w, r, member, user, req)
}

func (e *instanceEmail) save(w http.ResponseWriter, r *http.Request, member db.Member, user db.User, req emailSettingsRequest) {
	h, ctx := e.h, r.Context()
	if !h.requirePasskeysAvailable(w) {
		return
	}
	token, _ := sessionTokenFromRequest(r)
	session := auth.SessionIDFromToken(token)
	if session == "" {
		writeError(w, 403, "a signed-in session is required")
		return
	}
	period, err := readTwoFactorPeriod(ctx, h.Queries, user.ID)
	if err != nil {
		writeError(w, 500, "could not read passkey setup")
		return
	}
	settings, _ := json.Marshal(req.Settings)
	scope := passkeyCeremonyScope{purpose: passkeyCeremonyConfigApproval, confirmationBinding: sha256Hex(
		fmt.Sprintf("instance-email:%s:%d:%s:%s:%s", uuidToString(e.workspace), req.Version, session, uuidToString(period.id), settings))}
	if req.Proof == nil {
		h.beginPasskeyAssertion(w, r, user, scope)
		return
	}
	if req.Proof.Method != twoFactorMethodPasskey || !req.Proof.complete() {
		writeError(w, 400, "a passkey assertion is required")
		return
	}

	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, 500, "could not save email settings")
		return
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	locked, err := q.LockUserForDeletion(ctx, user.ID)
	if err != nil || locked.DeletedAt.Valid {
		writeError(w, http.StatusConflict, "account no longer available")
		return
	}
	if err := lockTwoFactorPeriod(ctx, q, user.ID, period); err != nil {
		writeError(w, 409, "passkey setup changed")
		return
	}
	if _, err := q.LockWorkspaceForRepoApproval(ctx, e.workspace); err != nil {
		writeError(w, 409, "operator workspace changed")
		return
	}
	member, err = q.GetMemberForUpdate(ctx, member.ID)
	if err != nil || !canManageInstanceEmail(member) {
		writeError(w, 403, "operator workspace ownership required")
		return
	}
	if _, err = tx.Exec(ctx, `LOCK TABLE instance_email_revision IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		writeError(w, 500, "could not lock email settings")
		return
	}
	current, err := readInstanceEmail(ctx, tx)
	if err != nil {
		writeError(w, 500, "could not load email settings")
		return
	}
	if current.Version != req.Version {
		writeError(w, 409, "email settings changed")
		return
	}

	sender := h.EmailService.SettingsSender(req.Settings)
	custom := req.Settings.Address != "" || req.Settings.Name != ""
	changed := sender != h.EmailService.SettingsSender(current.EmailSettings)
	var tested bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM instance_email_test WHERE actor_id=$1 AND sender=$2 AND version=$3
  AND accepted_at > now() - interval '15 minutes')`, user.ID, sender, req.Version).Scan(&tested)
	if err != nil {
		writeError(w, 500, "could not check test delivery")
		return
	}
	if custom && changed && !tested {
		writeError(w, 422, "send a successful test from this sender before saving")
		return
	}

	accepted, err := h.acceptPasskeyWith(ctx, q, user.ID, scope, *req.Proof)
	if err != nil {
		writeError(w, 500, "could not verify passkey")
		return
	}
	if accepted {
		_, err = tx.Exec(ctx, `INSERT INTO instance_email_revision(version,settings,actor_id,actor_email,fallback) VALUES ($1,$2,$3,$4,$5)`,
			current.Version+1, settings, user.ID, locked.Email, current.Fallback && custom && !tested)
	}
	if err != nil || tx.Commit(ctx) != nil {
		writeError(w, 500, "could not save email settings")
		return
	}
	if !accepted {
		writeError(w, 403, "passkey assertion was rejected")
		return
	}
	w.WriteHeader(204)
}

func canManageInstanceEmail(member db.Member) bool {
	return capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true})
}

func anonymizeInstanceEmailActor(ctx context.Context, tx pgx.Tx, userID pgtype.UUID) error {
	if _, err := tx.Exec(ctx, "DELETE FROM instance_email_test WHERE actor_id=$1", userID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE instance_email_revision SET actor_id=NULL, actor_email=NULL WHERE actor_id=$1", userID)
	return err
}
