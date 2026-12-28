package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
)

type githubQuotaInstallation struct {
	AccountLogin   string                 `json:"account_login"`
	InstallationID *int64                 `json:"installation_id,omitempty"`
	Quota          *ghsnapshot.RateStatus `json:"quota"`
}

func (h *Handler) GetGitHubRateLimit(w http.ResponseWriter, r *http.Request) {
	id := h.resolveWorkspaceID(r)
	member, ok := h.requireWorkspaceMember(w, r, id, "workspace not found")
	if !ok {
		return
	}
	wsID, ok := parseUUIDOrBadRequest(w, id, "workspace_id")
	if !ok {
		return
	}
	installs, err := h.Queries.ListGitHubInstallationsByWorkspace(r.Context(), wsID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read GitHub installations")
		return
	}
	var client *ghsnapshot.Client
	if h.PRRefresh != nil {
		client = h.PRRefresh.Client()
	}
	canManage := roleAllowed(member.Role, "owner", "admin")
	ids := make([]int64, len(installs))
	for i, in := range installs {
		ids[i] = in.InstallationID
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	windows, callers := client.QuotaStatus(ctx, ids)
	rows := make([]githubQuotaInstallation, 0, len(installs))
	for _, in := range installs {
		row := githubQuotaInstallation{AccountLogin: in.AccountLogin}
		if canManage {
			row.InstallationID = &in.InstallationID
		}
		if quota, known := windows[in.InstallationID]; known {
			row.Quota = &quota
		}
		rows = append(rows, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"configured": client.Enabled(), "installations": rows, "callers": callers,
	})
}
