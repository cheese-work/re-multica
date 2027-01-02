package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/a2uiexpress"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type savedDashboard struct {
	ID        string               `json:"id,omitempty"`
	Source    string               `json:"source,omitempty"`
	Surface   *a2uiexpress.Surface `json:"surface"`
	UpdatedAt *string              `json:"updated_at"`
}

var errDashboardQueryForbidden = errors.New("you may not read this metric")

func quotaDashboardAccess(r *http.Request, member db.Member) bool {
	return !isMachineCredentialActor(r) && capability.Can(member.Role, capability.AppConnectionManage, capability.Resource{Visible: true})
}

func authorizeDashboardQuery(query string, quotaAccess bool) error {
	switch query {
	case "delivery.usd_per_merged_pr", "delivery.runs_per_merged_pr", "delivery.hours_start_to_merge",
		"delivery.wasted_usd_pct", "delivery.reverted_or_reopened_pct", "delivery.merged_prs":
		return nil
	case "sub2api.quota_pace_5h", "sub2api.quota_pace_7d":
		if quotaAccess {
			return nil
		}
		return errDashboardQueryForbidden
	default:
		return fmt.Errorf("unknown query %q", query)
	}
}

func (h *Handler) PutDashboardPage(w http.ResponseWriter, r *http.Request) {
	workspace := h.resolveWorkspaceID(r)
	member, ok := h.workspaceMember(w, r, workspace)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, workspace)
	if !ok {
		return
	}
	if !hidden.Empty() {
		writeError(w, http.StatusForbidden, errDashboardQueryForbidden.Error())
		return
	}
	var input struct{ Source string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid dashboard request")
		return
	}
	allowQuota := quotaDashboardAccess(r, member)
	surface, err := a2uiexpress.Compile(input.Source, func(query string) error {
		return authorizeDashboardQuery(query, allowQuota)
	})
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errDashboardQueryForbidden) {
			status = http.StatusForbidden
		}
		writeError(w, status, err.Error())
		return
	}
	raw, err := json.Marshal(surface)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not encode dashboard")
		return
	}
	record, err := h.Queries.UpsertDashboardPage(r.Context(), db.UpsertDashboardPageParams{
		WorkspaceID: parseUUID(workspace), Source: input.Source, Surface: raw, UpdatedBy: member.UserID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not save dashboard")
		return
	}
	writeJSON(w, http.StatusOK, savedDashboard{
		ID: uuidToString(record.ID), Source: record.Source, Surface: &surface, UpdatedAt: timestampToPtr(record.UpdatedAt),
	})
}

func (h *Handler) GetDashboardPage(w http.ResponseWriter, r *http.Request) {
	workspace := h.resolveWorkspaceID(r)
	member, ok := h.workspaceMember(w, r, workspace)
	if !ok {
		return
	}
	if hidden, ok := h.requestHiddenProjects(w, r, workspace); ok {
		h.respondDashboard(w, r, parseUUID(workspace), hidden.Empty(), quotaDashboardAccess(r, member), true)
	}
}

func (h *Handler) GetPluginDashboardPage(w http.ResponseWriter, r *http.Request) {
	caller, actor, ok := h.dashboardPluginViewer(w, r)
	if !ok {
		return
	}
	hidden, err := projectaccess.ForMember(r.Context(), h.Queries, actor.Member)
	if err != nil {
		writeProjectAccessError(w, r, uuidToString(caller.WorkspaceID), err)
		return
	}
	h.respondDashboard(w, r, caller.WorkspaceID, hidden.Empty(), quotaDashboardAccess(r, actor.Member), false)
}

func (h *Handler) respondDashboard(w http.ResponseWriter, r *http.Request, workspace pgtype.UUID, fullVisibility, allowQuota, includeSource bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !fullVisibility {
		writeJSON(w, http.StatusOK, savedDashboard{})
		return
	}
	record, err := h.Queries.GetDashboardPage(r.Context(), workspace)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusOK, savedDashboard{})
		return
	}
	var surface a2uiexpress.Surface
	if err != nil || json.Unmarshal(record.Surface, &surface) != nil || len(surface.CreateSurface.Components) == 0 {
		writeError(w, http.StatusInternalServerError, "could not load dashboard")
		return
	}

	visible := []a2uiexpress.Component{surface.CreateSurface.Components[0]}
	visible[0].Children = nil
	for _, card := range surface.CreateSurface.Components[1:] {
		if authorizeDashboardQuery(card.Query, allowQuota) == nil {
			visible = append(visible, card)
			visible[0].Children = append(visible[0].Children, card.ID)
		}
	}
	surface.CreateSurface.Components = visible
	result := savedDashboard{ID: uuidToString(record.ID), Surface: &surface, UpdatedAt: timestampToPtr(record.UpdatedAt)}
	// Unmounted declarations can also contain quota queries.
	if includeSource {
		if _, err := a2uiexpress.Compile(record.Source, func(query string) error {
			return authorizeDashboardQuery(query, allowQuota)
		}); err == nil {
			result.Source = record.Source
		}
	}
	writeJSON(w, http.StatusOK, result)
}
