package handler

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func isBoolSetting(v any) bool { _, ok := v.(bool); return ok }

// workspaceSettingsProposalKeys are the settings a run may propose, each with
// its value check. A null value proposes removing the key.
var workspaceSettingsProposalKeys = map[string]func(any) bool{
	"github_enabled":               isBoolSetting,
	"github_pr_sidebar_enabled":    isBoolSetting,
	"github_auto_link_prs_enabled": isBoolSetting,
	"co_authored_by_enabled":       isBoolSetting,
	agentGitIdentityModeKey:        func(v any) bool { return v == AgentGitIdentityModeBot || v == AgentGitIdentityModeHost },
	prMergeStatusKey:               func(v any) bool { s, ok := v.(string); return ok && statusKeyShape.MatchString(s) },
}

var statusKeyShape = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// secretSettingKey matches setting names that would hold key material.
var secretSettingKey = regexp.MustCompile(`(?i)token|secret|passw|pwd|credential|api_?key|private_?key|bearer|cookie|(^|[_.-])(auth|authorization|key|pat)($|[_.-])`)

type workspaceSettingsProposalRequest struct {
	Patch      json.RawMessage `json:"patch"`
	Reason     string          `json:"reason"`
	RequestKey string          `json:"request_key"`
}

// settingsDiffEntry is one patched key; a null after removes it.
type settingsDiffEntry struct {
	Key    string `json:"key"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

// WorkspaceSettingsProposalResponse holds the stored patch and its diff against
// the settings it was proposed on.
type WorkspaceSettingsProposalResponse struct {
	AgentConfigProposalResponse
	TargetKind string `json:"target_kind"`
}

// CreateWorkspaceSettingsProposal records a run's workspace settings patch; it
// changes no setting or run.
func (h *Handler) CreateWorkspaceSettingsProposal(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeError(w, http.StatusForbidden, "only an agent run can propose workspace settings")
		return
	}
	wsID, ok := parseUUIDOrBadRequest(w, workspaceIDFromURL(r, "id"), "workspace id")
	if !ok {
		return
	}
	member, ok := h.workspaceMember(w, r, uuidToString(wsID))
	if !ok {
		return
	}
	task, sourceKind, sourceID, status, msg := h.agentConfigProposalSource(r, h.Queries, h.DB, wsID, pgtype.UUID{})
	if status == 0 && (projectaccess.IsGuestRole(member.Role) || task.OriginatorUserID != member.UserID) {
		status, msg = http.StatusForbidden, "only a workspace member's run can propose workspace settings"
	}
	patch, req, err := decodeWorkspaceSettingsProposal(r.Body)
	if status == 0 && err != nil {
		status, msg = http.StatusBadRequest, err.Error()
	}
	if status != 0 {
		writeError(w, status, msg)
		return
	}
	patchJSON, _ := json.Marshal(patch)
	input, _ := json.Marshal([]any{"workspace", uuidToString(wsID), json.RawMessage(patchJSON), req.Reason})
	digest := sha256Hex(string(input))
	p := db.CreateAgentConfigProposalParams{WorkspaceID: wsID, RequesterAgentID: task.AgentID, TaskID: task.ID,
		SourceKind: sourceKind, SourceID: sourceID, RequestKey: cmp.Or(req.RequestKey, "auto:"+digest),
		InputDigest: digest, Reason: req.Reason, TargetKind: "workspace"}
	row, code, ok := h.proposeOnce(w, r, p, func(p *db.CreateAgentConfigProposalParams) (int, string) {
		ws, err := h.Queries.GetWorkspace(r.Context(), wsID)
		if err != nil {
			return http.StatusNotFound, "workspace not found"
		}
		current := map[string]any{}
		dec := json.NewDecoder(bytes.NewReader(ws.Settings))
		dec.UseNumber()
		if dec.Decode(&current) != nil || current == nil {
			current = map[string]any{}
		}
		canonical, _ := json.Marshal(current)
		diff, changed := []settingsDiffEntry{}, false
		for _, key := range slices.Sorted(maps.Keys(patch)) {
			diff = append(diff, settingsDiffEntry{Key: key, Before: current[key], After: patch[key]})
			changed = changed || !reflect.DeepEqual(current[key], patch[key])
		}
		if !changed {
			return http.StatusBadRequest, "patch changes nothing; every key already has the proposed value"
		}
		p.BeforeHash = sha256Hex(string(canonical))
		p.Changes, _ = json.Marshal(map[string]any{"patch": json.RawMessage(patchJSON), "diff": diff})
		return 0, ""
	})
	if ok {
		writeJSON(w, code, WorkspaceSettingsProposalResponse{TargetKind: row.TargetKind, AgentConfigProposalResponse: AgentConfigProposalResponse{
			ID: uuidToString(row.ID), Status: row.Status, TaskID: uuidToString(row.TaskID),
			SourceKind: row.SourceKind, SourceID: uuidToString(row.SourceID), Changes: row.Changes}})
	}
}

// decodeWorkspaceSettingsProposal accepts one object with a patch of unique,
// allowlisted, credential-free settings. Errors never echo a value.
func decodeWorkspaceSettingsProposal(body io.Reader) (map[string]any, workspaceSettingsProposalRequest, error) {
	var req workspaceSettingsProposalRequest
	limited := &io.LimitedReader{R: body, N: 64<<10 + 1}
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil {
		return nil, req, errors.New("invalid request body")
	}
	if _, err := dec.Token(); err != io.EOF || limited.N == 0 {
		return nil, req, errors.New("request body must hold exactly one JSON object of at most 64 KiB")
	}
	pd := json.NewDecoder(bytes.NewReader(req.Patch))
	if tok, err := pd.Token(); err != nil || tok != json.Delim('{') {
		return nil, req, errors.New("patch must be a JSON object of settings")
	}
	patch := map[string]any{}
	for pd.More() {
		tok, err := pd.Token()
		key, _ := tok.(string)
		var value any
		if err != nil || pd.Decode(&value) != nil {
			return nil, req, errors.New("invalid request body")
		}
		text, _ := value.(string)
		check, known := workspaceSettingsProposalKeys[key]
		_, seen := patch[key]
		switch {
		case secretSettingKey.MatchString(key) || proposalHasCredential(key) || proposalHasCredential(text):
			return nil, req, errors.New("settings proposals must not contain credentials")
		case !known:
			return nil, req, fmt.Errorf("unknown settings key; propose only %s", strings.Join(slices.Sorted(maps.Keys(workspaceSettingsProposalKeys)), ", "))
		case seen:
			return nil, req, fmt.Errorf("duplicate settings key %q", key)
		case value != nil && !check(value):
			return nil, req, fmt.Errorf("%s has an invalid value", key)
		}
		patch[key] = value
	}
	req.Reason = strings.TrimSpace(req.Reason)
	switch {
	case len(patch) == 0:
		return nil, req, errors.New("patch must set at least one setting")
	case req.Reason == "" || utf8.RuneCountInString(req.Reason) > 500:
		return nil, req, errors.New("reason is required and must be 500 characters or fewer")
	case len(req.RequestKey) > 128:
		return nil, req, errors.New("request_key must be 128 characters or fewer")
	case proposalHasCredential(req.Reason) || proposalHasCredential(req.RequestKey):
		return nil, req, errors.New("settings proposals must not contain credentials")
	}
	return patch, req, nil
}
