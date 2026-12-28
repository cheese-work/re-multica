package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (h *Handler) checkSetupSkillRead(w http.ResponseWriter, r *http.Request, source pgtype.UUID, selected map[string]string) bool {
	if len(selected) == 0 {
		return true
	}
	viewer, err := h.skillViewerFor(r, source)
	if err != nil {
		writeError(w, 500, "failed to check skill access")
		return false
	}
	ids := make([]pgtype.UUID, 0, len(selected))
	for id := range selected {
		ids = append(ids, parseUUID(id))
	}
	skills, err := h.Queries.ListSkillsByIDs(r.Context(), db.ListSkillsByIDsParams{WorkspaceID: source, SkillIds: ids})
	if err != nil {
		writeError(w, 500, "failed to check skill access")
		return false
	}
	if len(skills) != len(ids) {
		writeError(w, 409, "stale skill selection")
		return false
	}
	for _, skill := range skills {
		if !viewer.canViewSkill(skillAccessOf(skill)) {
			writeSkillAccessDenied(w)
			return false
		}
	}
	return true
}

func stageSetupDrafts(r *http.Request, q *db.Queries, plan *workspaceSetupPlan, copy setupStageCopy) error {
	source := parseUUID(plan.Source.Source)
	target := parseUUID(plan.Mapping[plan.Source.Source])
	requester := parseUUID(requestUserID(r))
	agents, err := json.Marshal(copy.Mapping["agent"])
	if err != nil {
		return err
	}

	// Insert every selected agent before resolving any squad edges.
	for _, kind := range []string{"agent", "skill", "squad"} {
		for _, item := range plan.Source.Items {
			if item.Kind != kind {
				continue
			}
			id, ok := copy.Mapping[kind][item.ID]
			if !ok {
				continue
			}
			name := item.Name
			if override, ok := plan.Choice.Overrides[item.ID]; ok {
				name = override.Name
			}
			n, err := q.StageWorkspaceDraft(r.Context(), db.StageWorkspaceDraftParams{
				ID: parseUUID(id), TargetID: target, Name: name, SourceID: parseUUID(item.ID),
				SourceWorkspaceID: source, Requester: requester, Kind: kind, AgentMap: agents,
			})
			if err != nil {
				return err
			}
			if n != 1 {
				return errors.New("draft source disappeared or has an unresolved leader")
			}
		}
	}
	return nil
}
