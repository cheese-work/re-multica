package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/a2uiexpress"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type dashboardPage struct {
	ID        string               `json:"id,omitempty"`
	Source    string               `json:"source,omitempty"`
	Surface   *a2uiexpress.Surface `json:"surface"`
	UpdatedAt *string              `json:"updated_at"`
}

// Only the dashboard's named queries can enter a saved spec. The temporary
// authoring syntax names the dataset, while the metric bridge uses metric IDs.
func dashboardCardMetric(query string) (name string, quota bool) {
	switch query {
	case "delivery.usd_per_merged_pr", "delivery.runs_per_merged_pr", "delivery.hours_start_to_merge",
		"delivery.wasted_usd_pct", "delivery.reverted_or_reopened_pct", "delivery.merged_prs":
		return strings.TrimPrefix(query, "delivery."), false
	case "sub2api.quota_pace_5h", "sub2api.quota_pace_7d":
		return strings.Replace(query, ".", "_", 1), true
	}
	return "", false
}

func (h *Handler) PutDashboardPage(w http.ResponseWriter, r *http.Request) {
	workspaceID := h.resolveWorkspaceID(r)
	member, ok := h.workspaceMember(w, r, workspaceID)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, workspaceID)
	if !ok {
		return
	}
	var req struct{ Source string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	canReadQuota := !isMachineCredentialActor(r) && capability.Can(member.Role, capability.AppConnectionManage, capability.Resource{Visible: true})
	forbidden := errors.New("you may not read this metric")
	surface, err := a2uiexpress.Compile(req.Source, func(query string) error {
		name, quota := dashboardCardMetric(query)
		switch {
		case name == "":
			return fmt.Errorf("unknown query %q", query)
		case !hidden.Empty() || quota && !canReadQuota:
			return fmt.Errorf("%w: %s", forbidden, query)
		}
		return nil
	})
	if errors.Is(err, forbidden) {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	raw, err := json.Marshal(surface)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to encode the page")
		return
	}
	page, err := h.Queries.UpsertDashboardPage(r.Context(), db.UpsertDashboardPageParams{
		WorkspaceID: parseUUID(workspaceID), Source: req.Source, Surface: raw, UpdatedBy: member.UserID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save the page")
		return
	}
	writeJSON(w, http.StatusOK, dashboardPage{uuidToString(page.ID), req.Source, &surface, timestampToPtr(page.UpdatedAt)})
}

func (h *Handler) GetDashboardPage(w http.ResponseWriter, r *http.Request) {
	workspaceID := h.resolveWorkspaceID(r)
	member, ok := h.workspaceMember(w, r, workspaceID)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, workspaceID)
	if ok {
		canReadQuota := !isMachineCredentialActor(r) && capability.Can(member.Role, capability.AppConnectionManage, capability.Resource{Visible: true})
		h.readDashboardPage(w, r, parseUUID(workspaceID), hidden, canReadQuota, true)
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
	canReadQuota := !isMachineCredentialActor(r) && capability.Can(actor.Member.Role, capability.AppConnectionManage, capability.Resource{Visible: true})
	h.readDashboardPage(w, r, caller.WorkspaceID, hidden, canReadQuota, false)
}

func (h *Handler) readDashboardPage(w http.ResponseWriter, r *http.Request, workspaceID pgtype.UUID, hidden projectaccess.Hidden, canReadQuota, includeSource bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	page, err := h.Queries.GetDashboardPage(r.Context(), workspaceID)
	if errors.Is(err, pgx.ErrNoRows) || !hidden.Empty() {
		writeJSON(w, http.StatusOK, dashboardPage{})
		return
	}
	var surface a2uiexpress.Surface
	if err != nil || json.Unmarshal(page.Surface, &surface) != nil || len(surface.CreateSurface.Components) == 0 {
		writeError(w, http.StatusInternalServerError, "failed to read the page")
		return
	}
	components := surface.CreateSurface.Components
	root := &components[0]
	root.Children = root.Children[:0]
	visible := components[:1]
	for _, card := range components[1:] {
		if name, quota := dashboardCardMetric(card.Query); name != "" && (!quota || canReadQuota) {
			root.Children = append(root.Children, card.ID)
			visible = append(visible, card)
		}
	}
	surface.CreateSurface.Components = visible
	response := dashboardPage{ID: uuidToString(page.ID), Surface: &surface, UpdatedAt: timestampToPtr(page.UpdatedAt)}
	if includeSource && len(visible) == len(components) {
		response.Source = page.Source
	}
	writeJSON(w, http.StatusOK, response)
}
