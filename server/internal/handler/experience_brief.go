package handler

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentquestion"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/experiencecard"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/yuin/goldmark/util"
)

// Read the source and destination audiences in the same statement as the cards.
// A missing project cannot satisfy either visibility check.
const claimExperienceCardsSQL = `
WITH target_audience AS (
    SELECT
        m.role AS membership
    FROM issue i
    JOIN project_member pm ON pm.workspace_id = i.workspace_id AND pm.project_id = i.project_id
    JOIN member m ON m.workspace_id = pm.workspace_id AND m.user_id = pm.user_id
    WHERE i.id = $1 AND i.workspace_id = $2
)
SELECT source.id, source.status_changed_at, source.experience_card,
       CASE WHEN source.project_id IS NOT DISTINCT FROM target.project_id THEN ARRAY[]::text[]
            ELSE ARRAY(SELECT membership FROM target_audience)
       END
FROM issue target
JOIN issue source ON source.workspace_id = target.workspace_id AND source.id <> target.id
LEFT JOIN project p ON p.id = source.project_id AND p.workspace_id = source.workspace_id
WHERE target.id = $1 AND target.workspace_id = $2
  AND COALESCE(target.project_id, '00000000-0000-0000-0000-000000000000') <> ALL($4::uuid[])
  AND source.status = ANY($3::text[]) AND source.experience_card IS NOT NULL
  AND COALESCE(source.project_id, '00000000-0000-0000-0000-000000000000') <> ALL($4::uuid[])
  AND (source.project_id IS NULL OR p.id IS NOT NULL)
  AND (target.project_id IS NULL OR EXISTS (
      SELECT 1 FROM project dest WHERE dest.id = target.project_id AND dest.workspace_id = target.workspace_id
  ))
  AND (source.project_id IS NOT DISTINCT FROM target.project_id
       OR source.project_id IS NULL OR p.visibility = 'workspace')
`

func (h *Handler) claimExperienceCards(ctx context.Context, task db.AgentTaskQueue, workspace db.Workspace, ownerID pgtype.UUID, trigger, projectTitle string, repos []RepoData) []experiencecard.BriefCandidate {
	workspaceID := workspace.ID
	var settings struct {
		Enabled bool `json:"experience_start_gate"`
	}
	// Keep this workspace setting off until the blind-run signal and content
	// review are available. Claim selection is independent of the close gate.
	if json.Unmarshal(workspace.Settings, &settings) != nil || !settings.Enabled {
		return nil
	}
	issue, err := h.Queries.GetIssue(ctx, task.IssueID)
	if err != nil || issue.WorkspaceID != workspaceID {
		return nil
	}
	var claimContext struct {
		ReviewHead string `json:"review_ci_admitted"`
	}
	if len(task.Context) != 0 && json.Unmarshal(task.Context, &claimContext) != nil {
		return nil
	}
	authors, review, err := h.reviewRuntimeInput(ctx, issue, task, reviewEvidenceForClaim)
	if err != nil || ((review || task.WorkflowStep.String == ciReviewStep || issue.Status == ciReviewStep || claimContext.ReviewHead != "") &&
		(authors.unknownAuthor || len(authors.names) == 0)) {
		return nil
	}
	hidden, err := projectaccess.ForPrincipals(ctx, h.Queries, workspaceID, projectaccess.RunPrincipals(task, ownerID)...)
	if err != nil {
		return nil
	}
	done, err := issuestatus.ExpandCategories(ctx, h.Queries, workspaceID, []string{issuestatus.CategoryDone})
	if err != nil {
		return nil
	}
	rows, err := h.DB.Query(ctx, claimExperienceCardsSQL, task.IssueID, workspaceID, done, hidden.IDs())
	if err != nil {
		return nil
	}
	defer rows.Close()

	named := string(util.UnescapePunctuations([]byte(issue.Title + "\n" + issue.Description.String + "\n" + trigger)))
	var scopes []experiencecard.Scope
	var cards []experiencecard.BriefCandidate
	writersByIssue := map[string][]experienceWriter{}
	for rows.Next() {
		var id pgtype.UUID
		var date time.Time
		var raw []byte
		var audience []string
		if rows.Scan(&id, &date, &raw, &audience) != nil {
			return nil
		}
		if slices.ContainsFunc(audience, func(membership string) bool {
			return !capability.Can(membership, capability.ProjectReadWorkspace, capability.Resource{Visible: true, Listed: true})
		}) {
			continue
		}
		var stored storedExperienceCard
		if json.Unmarshal(raw, &stored) != nil || stored.Card.Validate() != nil {
			continue
		}
		writersByIssue[uuidToString(id)] = stored.Writers
		cards = append(cards, experiencecard.BriefCandidate{IssueID: uuidToString(id), ClosedAt: date, Card: stored.Card})
	}
	if rows.Err() != nil {
		return nil
	}
	rows.Close()

	cards = slices.DeleteFunc(cards, func(card experiencecard.BriefCandidate) bool {
		return !experienceFitsReview(ctx, h.Queries, workspaceID, writersByIssue[card.IssueID], authors.names)
	})
	for _, card := range cards {
		for _, scope := range card.Card.AppliesTo {
			switch scope.Kind {
			case "repo":
				if !slices.ContainsFunc(repos, func(repo RepoData) bool {
					return agentquestion.RepoKey(repo.URL) == agentquestion.RepoKey(scope.Value)
				}) {
					continue
				}
			case "area":
				if !strings.EqualFold(projectTitle, scope.Value) && !namesPath(named, scope.Value) {
					continue
				}
			default:
				if !namesPath(named, scope.Value) {
					continue
				}
			}
			scopes = append(scopes, scope)
		}
	}
	return experiencecard.SelectForBrief(cards, scopes)
}

func experienceFitsReview(ctx context.Context, q *db.Queries, workspaceID pgtype.UUID, writers []experienceWriter, authors []string) bool {
	if len(authors) == 0 {
		return true
	}
	for _, writer := range writers {
		agent, err := q.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: parseUUID(writer.AgentID), WorkspaceID: workspaceID})
		if err != nil || slices.Contains(authors, agent.Name+" (Multica)") {
			return false
		}
	}
	return true
}
