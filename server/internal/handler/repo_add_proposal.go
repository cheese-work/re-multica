package handler

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const workspaceRepoAddOperation = "workspace.repo.add.v1"

type repoAddProposalInput struct {
	workspaceRepoRef
	Reason     string `json:"reason"`
	RequestKey string `json:"request_key"`
}

// CreateRepoAddProposal records one append-only change for the active run's
// source. Approval rollout has its own generation so card rollback also
// invalidates old proposals when direct configuration writes are off or logging.
func (h *Handler) CreateRepoAddProposal(w http.ResponseWriter, r *http.Request) {
	h.createWorkspaceConfigProposal(w, r, workspaceRepoAddOperation)
}

func (h *Handler) createWorkspaceConfigProposal(w http.ResponseWriter, r *http.Request, operation string) {
	w.Header().Set("Cache-Control", "no-store")
	generation := strings.TrimSpace(os.Getenv("MULTICA_CONFIG_APPROVAL_GENERATION"))
	if generation == "" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	principal, _ := middleware.PrincipalFromContext(ctx)
	if principal.CredentialType != middleware.CredentialTaskToken {
		writeError(w, http.StatusForbidden, "only an active agent run can propose workspace changes")
		return
	}
	member, ok := h.requireWorkspaceMember(w, r, workspaceIDFromURL(r, "id"), "workspace not found")
	if !ok {
		return
	}
	workspaceID := member.WorkspaceID
	task, sourceKind, sourceID, status, msg := h.agentConfigProposalSource(r, h.Queries, h.DB, workspaceID, pgtype.UUID{})
	if status != 0 {
		writeError(w, status, msg)
		return
	}
	if !canProposeWorkspaceRepo(ctx, h.Queries, workspaceID, task.OriginatorUserID) {
		writeError(w, http.StatusForbidden, "the run originator cannot read workspace repositories")
		return
	}
	if !h.requireTaskVisible(w, r, uuidToString(workspaceID), task, http.StatusNotFound, "proposal source not found") {
		return
	}
	var input repoAddProposalInput
	var patch workspaceConfigPatch
	var pause machinePauseInput
	var change []byte
	var reason, requestKey string
	var err error
	if operation == machinePauseOperation {
		pause, reason, requestKey, err = decodeMachinePauseProposal(r)
		change, _ = json.Marshal(pause)
	} else if operation == workspaceSettingsOperation {
		patch, reason, requestKey, err = decodeWorkspaceConfigProposal(r, "context", "settings", "reason", "request_key")
		change, _ = json.Marshal(patch)
	} else {
		input, change, err = decodeRepoAddProposal(r)
		reason, requestKey = input.Reason, input.RequestKey
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	digestInput, _ := json.Marshal([]any{operation, generation, reason, json.RawMessage(change)})
	digest := sha256Hex(string(digestInput))
	key := cmp.Or(requestKey, "auto:"+digest)
	params := db.GetAgentConfigProposalByRequestKeyParams{WorkspaceID: workspaceID, TaskID: task.ID, RequestKey: key}
	row, err := h.Queries.GetAgentConfigProposalByRequestKey(ctx, params)
	code := http.StatusOK
	if errors.Is(err, pgx.ErrNoRows) {
		ws, err := h.Queries.GetWorkspace(ctx, workspaceID)
		if err != nil {
			writeError(w, http.StatusNotFound, "workspace not found")
			return
		}
		beforeHash := sha256Hex(string(ws.Repos))
		if operation == machinePauseOperation {
			preview, revision, err := h.prepareMachinePause(ctx, workspaceID, task, pause)
			if err != nil {
				writeError(w, http.StatusBadRequest, "could not prepare the machine pause request")
				return
			}
			change, _ = json.Marshal(preview)
			beforeHash = revision
		} else if operation == workspaceSettingsOperation {
			preview, _, err := h.prepareWorkspaceConfigPatch(ctx, h.Queries, nil, ws, patch)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			change, _ = json.Marshal(preview)
			beforeHash = workspaceConfigRevision(ws)
		} else {
			var existing []workspaceRepoRef
			if err := json.Unmarshal(ws.Repos, &existing); err != nil {
				writeError(w, http.StatusInternalServerError, "failed to read the repository registry")
				return
			}
			if slices.ContainsFunc(existing, func(repo workspaceRepoRef) bool { return repo.URL == input.URL }) {
				writeError(w, http.StatusConflict, "this repository is already registered")
				return
			}
		}
		row, code, status, msg = h.saveAgentConfigProposal(r, db.CreateAgentConfigProposalParams{
			WorkspaceID: workspaceID, RequesterAgentID: task.AgentID, TaskID: task.ID,
			SourceKind: sourceKind, SourceID: sourceID, Reason: reason, RequestKey: key,
			InputDigest: digest, Changes: change, BeforeHash: beforeHash,
			Operation:          pgtype.Text{String: operation, Valid: true},
			ExpiresAt:          pgtype.Timestamptz{Time: time.Now().Add(24 * time.Hour), Valid: true},
			ApprovalGeneration: pgtype.Text{String: generation, Valid: true},
		})
		if status != 0 {
			writeError(w, status, msg)
			return
		}
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read proposal")
		return
	}
	if code == http.StatusOK {
		_, kind, id, status, _ := h.agentConfigProposalSource(r, h.Queries, h.DB, workspaceID, row.SourceID)
		if status != 0 || kind != row.SourceKind || id != row.SourceID {
			writeError(w, http.StatusConflict, "this proposal's source no longer belongs to this run")
			return
		}
	}
	if row.InputDigest != digest {
		writeError(w, http.StatusConflict, "request key already binds a different proposal")
		return
	}
	writeJSON(w, code, struct {
		AgentConfigProposalResponse
		Operation string    `json:"operation"`
		ExpiresAt time.Time `json:"expires_at"`
	}{
		AgentConfigProposalResponse: AgentConfigProposalResponse{ID: uuidToString(row.ID), Status: row.Status,
			TaskID: uuidToString(row.TaskID), SourceKind: row.SourceKind, SourceID: uuidToString(row.SourceID), Changes: row.Changes},
		Operation: row.Operation.String, ExpiresAt: row.ExpiresAt.Time,
	})
}

func decodeRepoAddProposal(r *http.Request) (repoAddProposalInput, []byte, error) {
	var input repoAddProposalInput
	raw, err := decodeConfigProposalObject(r.Body, "url", "description", "sparse_paths", "reason", "request_key")
	if err != nil {
		return input, nil, errors.New("invalid repository proposal fields")
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return input, nil, errors.New("invalid repository proposal values")
	}
	input.URL = strings.TrimSpace(input.URL)
	input.Reason = strings.TrimSpace(input.Reason)
	if input.Reason == "" || utf8.RuneCountInString(input.Reason) > 500 || len(input.RequestKey) > 128 {
		return input, nil, errors.New("reason is required (up to 500 characters); request key can have up to 128 bytes")
	}
	if !validProposalRepoURL(input.URL) {
		return input, nil, errors.New("use a Git repository URL without credentials, a query, or a fragment")
	}
	for _, value := range slices.Concat([]string{input.Reason, input.RequestKey, input.Description}, input.SparsePaths) {
		if configProposalHasCredential(value) {
			return input, nil, errors.New("repository proposals must not contain credentials")
		}
	}
	change, err := validateAndNormalizeWorkspaceRepos([]workspaceRepoRef{input.workspaceRepoRef})
	if err != nil {
		return input, nil, errors.New("invalid repository or sparse checkout paths")
	}
	return input, change, nil
}

func validProposalRepoURL(raw string) bool {
	if !isValidGitRepoURL(raw) || strings.ContainsAny(raw, "?#\\") || strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	candidate := raw
	if !strings.Contains(raw, "://") {
		host, path, _ := strings.Cut(raw, ":")
		// Git interprets a double colon as a remote helper, not as SSH.
		if strings.HasPrefix(path, ":") {
			return false
		}
		candidate = "ssh://" + host + "/" + path
	}
	u, err := url.Parse(candidate)
	if err != nil || u.Hostname() == "" || strings.Trim(u.Path, "/") == "" || strings.ContainsFunc(u.Path, unicode.IsControl) || configProposalHasCredential(candidate) || configProposalHasCredential(u.Path) {
		return false
	}
	_, password := u.User.Password()
	return !password && (u.User == nil || u.Scheme == "ssh" && u.User.Username() == "git")
}

func canProposeWorkspaceRepo(ctx context.Context, q *db.Queries, workspaceID, userID pgtype.UUID) bool {
	if !userID.Valid {
		return false
	}
	member, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{WorkspaceID: workspaceID, UserID: userID})
	return err == nil && capability.Can(member.Role, capability.WorkspaceReadFull, capability.Resource{Visible: true, Listed: true})
}
