package handler

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
)

type githubQuotaInstallation struct {
	AccountLogin string                 `json:"account_login"`
	Quota        *ghsnapshot.RateStatus `json:"quota"`
	GraphQL      *ghsnapshot.RateStatus `json:"graphql,omitempty"`
}

func (h *Handler) GetGitHubRateLimit(w http.ResponseWriter, r *http.Request) {
	id := h.resolveWorkspaceID(r)
	_, ok := h.requireWorkspaceMember(w, r, id, "workspace not found")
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
	client := h.githubQuotaClient()
	ids := make([]int64, len(installs))
	for i, in := range installs {
		ids[i] = in.InstallationID
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	core, graphql, callers := client.QuotaStatus(ctx, ids)
	rows := make([]githubQuotaInstallation, 0, len(installs))
	for _, in := range installs {
		row := githubQuotaInstallation{AccountLogin: in.AccountLogin}
		if quota, known := core[in.InstallationID]; known {
			row.Quota = &quota
		}
		if quota, known := graphql[in.InstallationID]; known {
			row.GraphQL = &quota
		}
		rows = append(rows, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"configured": client.Enabled(), "installations": rows, "callers": callers,
	})
}

func (h *Handler) githubQuotaClient() *ghsnapshot.Client {
	if h.PRRefresh == nil {
		return nil
	}
	return h.PRRefresh.Client()
}

// Read admission shares the grant route's task and repository checks.
func (h *Handler) admitManagedGitHubRead(w http.ResponseWriter, r *http.Request, wsID pgtype.UUID, owner, bucket string) string {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	installs, err := h.Queries.ListGitHubInstallationsByWorkspace(ctx, wsID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "GitHub quota check unavailable")
		return "quota_unavailable"
	}
	for _, in := range installs {
		if !strings.EqualFold(in.AccountLogin, owner) {
			continue
		}
		if wait := h.githubQuotaClient().AdmitProxyRead(ctx, in.InstallationID, bucket); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Round(time.Second)/time.Second)))
			writeError(w, http.StatusTooManyRequests, (&ghsnapshot.RateLimitError{RetryAfter: wait.Round(time.Second), Shed: true}).Error())
			return "quota_deferred"
		}
		break
	}
	w.WriteHeader(http.StatusNoContent)
	return "admitted"
}
