package handler

import (
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
	"io"
	"net/http"
	"time"
)

type setupStart struct {
	Choice    setupChoice `json:"choice"`
	Revision  string      `json:"revision"`
	ExpiresAt time.Time   `json:"expires_at"`
}
type setupReceipt struct {
	ID        string    `json:"setup_id"`
	TargetID  string    `json:"target_workspace_id"`
	Revision  string    `json:"revision"`
	ExpiresAt time.Time `json:"expires_at"`
	State     string    `json:"state"`
}

const setupReceiptColumns = `id::text,target_id::text,plan_revision,expires_at,CASE WHEN staged_at IS NOT NULL THEN 'staged' WHEN expires_at>clock_timestamp() AND reserved_slug IS NOT NULL THEN 'planned' ELSE 'expired' END`

// ApplyWorkspaceSetup only commits a receipt and a lease. Staging is a later slice.
func (h *Handler) ApplyWorkspaceSetup(w http.ResponseWriter, r *http.Request) {
	if h.workspaceSetupManifest(w, r) == nil {
		return
	}
	var req setupStart
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, 400, "invalid setup request")
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		writeError(w, 400, "expected one setup request")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 200 || req.Revision == "" {
		writeError(w, 400, "revision and idempotency key are required")
		return
	}
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, 500, "failed to start setup")
		return
	}
	defer tx.Rollback(r.Context())
	// Lock key before slug. Read the committed receipt before freshness checks,
	// including after source edits or lease expiry.
	_, err = tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "setup-key:"+requestUserID(r)+":"+key)
	if err != nil {
		writeError(w, 500, "failed to lock setup")
		return
	}
	var sourceLock string
	if err = tx.QueryRow(r.Context(), `SELECT id::text FROM workspace WHERE id=$1 FOR KEY SHARE`, parseUUID(chi.URLParam(r, "id"))).Scan(&sourceLock); err != nil {
		writeError(w, 404, "workspace not found")
		return
	}
	fingerprint := setupFingerprint([]any{sourceLock, req})
	var receipt setupReceipt
	var previous string
	var source string
	err = tx.QueryRow(r.Context(), `SELECT `+setupReceiptColumns+`,body_fingerprint,workspace_id::text FROM workspace_setup WHERE owner_id=$1 AND idempotency_key=$2`, parseUUID(requestUserID(r)), key).Scan(&receipt.ID, &receipt.TargetID, &receipt.Revision, &receipt.ExpiresAt, &receipt.State, &previous, &source)
	if err == nil {
		if previous != fingerprint || source != sourceLock {
			writeError(w, 409, "idempotency key body mismatch")
			return
		}
		receipt.ExpiresAt = receipt.ExpiresAt.UTC()
		writeJSON(w, 200, receipt)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 500, "failed to read setup")
		return
	}
	if !req.ExpiresAt.After(time.Now()) || req.ExpiresAt.After(time.Now().Add(time.Hour)) {
		writeError(w, 409, "stale plan")
		return
	}
	if err = h.lockSetupSlug(w, r, tx, req.Choice.Target.Slug); err != nil {
		return
	}
	th := *h
	th.DB = tx
	th.Queries = h.Queries.WithTx(tx)
	plan := th.buildWorkspaceSetupPlan(w, r, req.Choice, req.ExpiresAt, 409)
	if plan == nil {
		return
	}
	if plan.Revision != req.Revision || setupHasBlockers(plan) {
		writeError(w, 409, "stale plan")
		return
	}
	_, err = tx.Exec(r.Context(), `UPDATE workspace_setup SET reserved_slug=NULL WHERE reserved_slug=$1 AND expires_at<=clock_timestamp()`, req.Choice.Target.Slug)
	if err == nil {
		receipt = setupReceipt{uuid.NewString(), plan.Mapping[plan.Source.Source], plan.Revision, req.ExpiresAt, "planned"}
		_, err = tx.Exec(r.Context(), `INSERT INTO workspace_setup(id,workspace_id,owner_id,idempotency_key,body_fingerprint,plan_revision,target_id,reserved_slug,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, parseUUID(receipt.ID), parseUUID(plan.Source.Source), parseUUID(requestUserID(r)), key, fingerprint, plan.Revision, parseUUID(receipt.TargetID), req.Choice.Target.Slug, req.ExpiresAt)
	}
	if err != nil {
		if isUniqueViolation(err) {
			writeError(w, 409, "target slug reserved")
		} else {
			writeError(w, 500, "failed to save setup")
		}
		return
	}
	if err = tx.Commit(r.Context()); err != nil {
		writeError(w, 500, "failed to commit setup")
		return
	}
	receipt.ExpiresAt = receipt.ExpiresAt.UTC()
	writeJSON(w, 200, receipt)
}

func (h *Handler) GetWorkspaceSetupStatus(w http.ResponseWriter, r *http.Request) {
	if h.workspaceSetupManifest(w, r) == nil {
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "setupID"), "setup_id")
	if !ok {
		return
	}
	var receipt setupReceipt
	err := h.DB.QueryRow(r.Context(), `SELECT `+setupReceiptColumns+` FROM workspace_setup WHERE id=$1 AND workspace_id=$2 AND owner_id=$3`, id, parseUUID(chi.URLParam(r, "id")), parseUUID(requestUserID(r))).Scan(&receipt.ID, &receipt.TargetID, &receipt.Revision, &receipt.ExpiresAt, &receipt.State)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, 404, "setup not found")
		} else {
			writeError(w, 500, "failed to read setup")
		}
		return
	}
	receipt.ExpiresAt = receipt.ExpiresAt.UTC()
	writeJSON(w, 200, receipt)
}

// Shared by ordinary create and setup start; all checks happen after the lock.
func (h *Handler) lockSetupSlug(w http.ResponseWriter, r *http.Request, tx pgx.Tx, slug string) error {
	_, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "setup-slug:"+slug)
	if err != nil {
		writeError(w, 500, "failed to lock target slug")
		return err
	}
	var source, owner string
	err = tx.QueryRow(r.Context(), `SELECT workspace_id::text,owner_id::text FROM workspace_setup WHERE reserved_slug=$1 AND expires_at>clock_timestamp()`, slug).Scan(&source, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		writeError(w, 500, "failed to check target slug")
		return err
	}
	ctx := featureflag.WithEvalContext(r.Context(), featureflag.EvalContext{WorkspaceID: source, UserID: owner})
	if h.FeatureFlags.IsEnabled(ctx, featureflags.WorkspaceOnboarding, false) {
		writeError(w, 409, "target slug reserved")
		return errors.New("target slug reserved")
	}
	return nil
}
