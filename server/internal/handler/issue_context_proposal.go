package handler

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type settingsFiling struct {
	Channel string `json:"channel"`
	Name    string `json:"name"`
}

// CreateIssueContextProposal files a context-only proposal using an owner's token.
func (h *Handler) CreateIssueContextProposal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	generation := configApprovalGeneration()
	if generation == "" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	credential, ok := middleware.PersonalAccessTokenFromContext(ctx)
	principal, _ := middleware.PrincipalFromContext(ctx)
	if !ok || (principal.CredentialType != middleware.CredentialPAT && principal.CredentialType != middleware.CredentialMCPOAuth) {
		writeError(w, http.StatusForbidden, "an owner token is required")
		return
	}
	workspaceID := workspaceIDFromURL(r, "id")
	filing := settingsFiling{Channel: "PAT", Name: credential.TokenName}
	switch {
	case r.Header.Get("X-Actor-Source") == "mcp":
		if credential.WorkspaceID == "" || credential.WorkspaceID != workspaceID ||
			!slices.Contains(auth.EffectivePATScopes(credential.Scopes), auth.PATScopeMCPWrite) {
			writeError(w, http.StatusForbidden, "a workspace-bound mcp:write token is required")
			return
		}
		filing.Channel = "MCP PAT"
		if principal.CredentialType == middleware.CredentialMCPOAuth {
			filing.Channel = "MCP OAuth"
			filing.Name = credential.ClientName
		}
	case principal.CredentialType != middleware.CredentialPAT || !auth.PATAllowsREST(credential.Scopes) ||
		(credential.WorkspaceID != "" && credential.WorkspaceID != workspaceID):
		writeError(w, http.StatusForbidden, "an owner PAT is required")
		return
	}
	member, ok := h.requireWorkspaceMember(w, r, workspaceID, "workspace not found")
	if !ok {
		return
	}
	if uuidToString(member.UserID) != credential.UserID ||
		!capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true}) {
		writeError(w, http.StatusForbidden, "only a workspace owner can file this proposal")
		return
	}
	issue, ok := h.loadIssueForUserWithDescription(w, r, chi.URLParam(r, "issueRef"), false)
	if !ok {
		return
	}
	if issue.WorkspaceID != member.WorkspaceID {
		http.NotFound(w, r)
		return
	}
	patch, reason, requestKey, err := decodeWorkspaceConfigProposal(r, "context", "reason", "request_key")
	if err != nil || patch.Context == nil {
		writeError(w, http.StatusBadRequest, "provide context, reason and an optional request key")
		return
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to file the context proposal")
		return
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	// Serialize filing with workspace updates and decline.
	ws, err := q.LockWorkspaceForRepoApproval(ctx, member.WorkspaceID)
	if isNotFound(err) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read workspace")
		return
	}

	digestInput, _ := json.Marshal([]any{generation, credential.UserID, reason, patch})
	digest := sha256Hex(string(digestInput))
	key := cmp.Or(requestKey, "auto:"+digest)
	revision := workspaceConfigRevision(ws)
	var id, status, storedDigest string
	var replaceable bool
	err = tx.QueryRow(ctx, `
SELECT id::text, status, input_digest,
	status = 'declined' OR (status = 'pending' AND (expires_at <= clock_timestamp() OR before_hash <> $4))
FROM agent_config_proposal
WHERE workspace_id = $1 AND source_kind = 'issue' AND source_id = $2 AND request_key = $3`,
		ws.ID, issue.ID, key, revision).Scan(&id, &status, &storedDigest, &replaceable)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusInternalServerError, "failed to read the context proposal")
		return
	}
	if err == nil && storedDigest != digest {
		writeError(w, http.StatusConflict, "request key already binds a different proposal")
		return
	}
	code := http.StatusOK
	if errors.Is(err, pgx.ErrNoRows) || replaceable {
		change, _, err := h.prepareWorkspaceConfigPatch(ctx, q, tx, ws, patch)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		preview, _ := json.Marshal(struct {
			workspaceConfigChange
			Filing settingsFiling `json:"filing"`
		}{change, filing})
		if replaceable {
			// Retain the old card and free its key. The archive key is longer
			// than any accepted request key, so it cannot collide with a caller.
			_, err = tx.Exec(ctx, `
UPDATE agent_config_proposal
SET request_key = repeat('~', 129) || id::text,
    expires_at = LEAST(expires_at, clock_timestamp())
WHERE id = $1 AND workspace_id = $2`, id, ws.ID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "failed to retire the previous context proposal")
				return
			}
		}
		err = tx.QueryRow(ctx, `
INSERT INTO agent_config_proposal (workspace_id, source_kind, source_id, request_key,
	input_digest, changes, reason, before_hash, operation, approval_generation, expires_at)
VALUES ($1, 'issue', $2, $3, $4, $5, $6, $7, $8, $9, clock_timestamp() + interval '24 hours')
RETURNING id::text, status`, ws.ID, issue.ID, key, digest, preview, reason,
			revision, workspaceSettingsOperation, generation).Scan(&id, &status)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to file the context proposal")
			return
		}
		code = http.StatusCreated
	}
	if err := tx.Commit(ctx); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to file the context proposal")
		return
	}
	issueRef := uuidToString(issue.ID)
	if prefix := issuePrefixForWorkspace(ws); prefix != "" && issue.Number > 0 {
		issueRef = fmt.Sprintf("%s-%d", prefix, issue.Number)
	}
	link := fmt.Sprintf("/%s/issues/%s#config-approval-%s", url.PathEscape(ws.Slug), url.PathEscape(issueRef), id)
	writeJSON(w, code, map[string]string{"id": id, "status": status, "url": link})
}

func (h *Handler) hasOtherPendingIssueContext(ctx context.Context, p db.AgentConfigProposal, generation string) (bool, error) {
	workspace, err := h.Queries.GetWorkspace(ctx, p.WorkspaceID)
	if err != nil {
		return false, err
	}
	var exists bool
	err = h.DB.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM agent_config_proposal
		WHERE workspace_id = $1 AND source_kind = 'issue' AND source_id = $2 AND id <> $3
		  AND operation = $4 AND changes->'after' ? 'context' AND status = 'pending'
		  AND approval_generation = $5 AND before_hash = $6 AND expires_at > clock_timestamp()
	)`, p.WorkspaceID, p.SourceID, p.ID, workspaceSettingsOperation, generation, workspaceConfigRevision(workspace)).Scan(&exists)
	return exists, err
}
