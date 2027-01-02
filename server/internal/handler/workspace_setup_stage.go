package handler

import (
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"io"
	"net/http"
	"time"
)

type setupStageCopy struct {
	Mapping    map[string]map[string]string `json:"mapping"`
	Unresolved []setupPlanReference         `json:"unresolved"`
}

// Unselected references remain inert and visible, not execution grants.
func setupHasBlockers(plan *workspaceSetupPlan) bool {
	for _, b := range plan.Blockers {
		if b != "unresolved_references" {
			return true
		}
	}
	return false
}

// StageWorkspaceSetup replays the original plan body against the ledger. The
// workspace and its copies become visible together, already guarded by the ledger.
func (h *Handler) StageWorkspaceSetup(w http.ResponseWriter, r *http.Request) {
	if h.workspaceSetupManifest(w, r) == nil {
		return
	}
	id, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "setupID"), "setup_id")
	if !ok {
		return
	}
	var req setupStart
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF {
		writeError(w, 400, "invalid setup request")
		return
	}
	if h.cfg.DisableWorkspaceCreation {
		writeError(w, 403, "workspace creation is disabled")
		return
	}
	if len(h.cfg.WorkspaceCreationAllowedEmails) > 0 {
		user, err := h.Queries.GetUser(r.Context(), parseUUID(requestUserID(r)))
		if err != nil || !contains(h.cfg.WorkspaceCreationAllowedEmails, user.Email) {
			writeError(w, 403, "workspace creation is restricted")
			return
		}
	}
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, 500, "failed to stage setup")
		return
	}
	defer tx.Rollback(r.Context())
	// One snapshot for the manifest, references and copied content.
	if _, err = tx.Exec(r.Context(), "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE"); err != nil {
		writeError(w, 500, "failed to stage setup")
		return
	}
	var receipt setupReceipt
	var fingerprint, slug string
	var saved []byte
	err = tx.QueryRow(r.Context(), `SELECT `+setupReceiptColumns+`,body_fingerprint,COALESCE(reserved_slug,''),staged_copy FROM workspace_setup WHERE id=$1 AND workspace_id=$2 AND owner_id=$3 FOR UPDATE`, id, parseUUID(chi.URLParam(r, "id")), parseUUID(requestUserID(r))).Scan(&receipt.ID, &receipt.TargetID, &receipt.Revision, &receipt.ExpiresAt, &receipt.State, &fingerprint, &slug, &saved)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 404, "setup not found")
		return
	}
	if err != nil {
		writeError(w, 409, "setup changed; retry")
		return
	}
	if fingerprint != setupFingerprint([]any{chi.URLParam(r, "id"), req}) {
		writeError(w, 409, "stale plan")
		return
	}
	if saved != nil {
		writeJSON(w, 200, json.RawMessage(saved))
		return
	}
	if slug != req.Choice.Target.Slug || !receipt.ExpiresAt.After(time.Now()) {
		writeError(w, 409, "stale plan")
		return
	}
	if _, err = tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "setup-slug:"+slug); err != nil {
		writeError(w, 500, "failed to lock slug")
		return
	}
	th := *h
	th.DB = tx
	th.Queries = h.Queries.WithTx(tx)
	plan := th.buildWorkspaceSetupPlan(w, r, req.Choice, req.ExpiresAt, 409)
	if plan == nil {
		return
	}
	if plan.Revision != receipt.Revision || setupHasBlockers(plan) {
		writeError(w, 409, "stale plan")
		return
	}
	plan.Mapping[plan.Source.Source] = receipt.TargetID
	copy := setupStageCopy{map[string]map[string]string{}, plan.Unresolved}
	for _, change := range plan.Diff {
		switch change.Kind {
		case "workspace", "status", "workflow", "project", "label", "agent", "skill", "squad":
		default:
			writeError(w, 409, "selection requires a later setup slice")
			return
		}
		if copy.Mapping[change.Kind] == nil {
			copy.Mapping[change.Kind] = map[string]string{}
		}
		copy.Mapping[change.Kind][change.SourceID] = plan.Mapping[change.SourceID]
	}
	if !th.checkSetupSkillRead(w, r, parseUUID(plan.Source.Source), copy.Mapping["skill"]) {
		return
	}
	_, err = tx.Exec(r.Context(), `INSERT INTO workspace(id,name,slug,issue_prefix,context,settings) SELECT $1,$2,$3,$4,CASE WHEN $5 THEN context ELSE NULL END,$7::jsonb FROM workspace WHERE id=$6`, parseUUID(receipt.TargetID), req.Choice.Target.Name, slug, req.Choice.Target.IssuePrefix, req.Choice.CopyContext, parseUUID(plan.Source.Source), []byte(`{"agent_git_identity_mode":"bot","`+service.WorkspaceSettingChildDoneTiming+`":"`+service.ChildDoneTimingDelivered+`"}`))
	if err == nil {
		_, err = th.Queries.CreateMember(r.Context(), db.CreateMemberParams{WorkspaceID: parseUUID(receipt.TargetID), UserID: parseUUID(requestUserID(r)), Role: "owner"})
	}
	if err == nil {
		err = stageSetupMetadata(r, tx, plan, copy)
	}
	if err == nil {
		err = stageSetupDrafts(r, th.Queries, plan, copy)
	}
	data, _ := json.Marshal(copy)
	if err == nil {
		err = tx.QueryRow(r.Context(), `UPDATE workspace_setup SET staged_at=clock_timestamp(),staged_copy=$2 WHERE id=$1 RETURNING staged_copy`, id, data).Scan(&data)
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		if writeWorkspaceContextLimitError(w, err) {
			return
		}
		writeError(w, 409, "setup copy failed; retry unchanged request")
		return
	}
	writeJSON(w, 200, json.RawMessage(data))
}

func stageSetupMetadata(r *http.Request, tx pgx.Tx, plan *workspaceSetupPlan, copy setupStageCopy) error {
	target := parseUUID(plan.Mapping[plan.Source.Source])
	if err := issuestatus.EnsureNewWorkspace(r.Context(), db.New(tx), target); err != nil {
		return err
	}
	for _, item := range plan.Source.Items {
		mapped, ok := copy.Mapping[item.Kind][item.ID]
		if !ok {
			continue
		}
		name := item.Name
		if o, ok := plan.Choice.Overrides[item.ID]; ok {
			name = o.Name
		}
		var sql string
		switch item.Kind {
		case "status":
			sql = `INSERT INTO issue_status(id,workspace_id,name,key,category,color,position,parks_agent,is_system) SELECT $1,$2,$3,key,category,color,position,true,is_system FROM issue_status WHERE id=$4 ON CONFLICT (workspace_id,key) DO UPDATE SET id=EXCLUDED.id,name=EXCLUDED.name,category=EXCLUDED.category,color=EXCLUDED.color,position=EXCLUDED.position,parks_agent=true,is_system=issue_status.is_system OR EXCLUDED.is_system`

		case "workflow":
			// Only status keys survive, and only when the selected status exists.
			sql = `INSERT INTO issue_workflow(id,workspace_id,name,is_default,initial_status_key,steps) SELECT $1,$2,$3,w.is_default,CASE WHEN EXISTS(SELECT 1 FROM issue_status WHERE workspace_id=$2 AND key=w.initial_status_key) THEN w.initial_status_key ELSE '' END,COALESCE((SELECT jsonb_agg(jsonb_build_object('status_key',s->>'status_key') ORDER BY n) FROM jsonb_array_elements(w.steps) WITH ORDINALITY e(s,n) WHERE EXISTS(SELECT 1 FROM issue_status WHERE workspace_id=$2 AND key=s->>'status_key')),'[]'::jsonb) FROM issue_workflow w WHERE id=$4`
		case "label", "project":
			n, err := db.New(tx).StageWorkspaceMetadata(r.Context(), db.StageWorkspaceMetadataParams{TargetID: target, ID: parseUUID(mapped), Name: name, SourceID: parseUUID(item.ID), Kind: item.Kind})
			if err != nil {
				return err
			}
			if n != 1 {
				return errors.New("source disappeared")
			}
			continue
		default:
			continue
		}
		tag, err := tx.Exec(r.Context(), sql, parseUUID(mapped), target, name, parseUUID(item.ID))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("source disappeared")
		}
	}
	// Project workflow edges use only the target IDs from this setup.
	for _, ref := range plan.Dependencies {
		project, ok := copy.Mapping["project"][ref.SourceID]
		if !ok {
			continue
		}
		workflow, ok := copy.Mapping["workflow"][ref.ReferenceID]
		if !ok {
			continue
		}
		if _, err := tx.Exec(r.Context(), `UPDATE project SET workflow_id=$2 WHERE id=$1 AND workspace_id=$3`, parseUUID(project), parseUUID(workflow), target); err != nil {
			return err
		}
	}
	return nil
}
