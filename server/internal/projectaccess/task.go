package projectaccess

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TaskQuerier is the subset of *db.Queries TaskProjects reads.
type TaskQuerier interface {
	ListCodeVerificationTaskProjects(context.Context, []pgtype.UUID) ([]db.ListCodeVerificationTaskProjectsRow, error)
	ListDocProjectIDs(context.Context, []pgtype.UUID) ([]db.ListDocProjectIDsRow, error)
	ListIssueProjectIDs(ctx context.Context, ids []pgtype.UUID) ([]db.ListIssueProjectIDsRow, error)
	ListAutopilotRunProjectIDs(ctx context.Context, ids []pgtype.UUID) ([]db.ListAutopilotRunProjectIDsRow, error)
}

// IsCodeVerificationTask reports whether the run reviews a comment's shell block.
func IsCodeVerificationTask(task db.AgentTaskQueue) bool {
	var qc quickCreateContext
	return len(task.Context) > 0 && json.Unmarshal(task.Context, &qc) == nil &&
		qc.Type == "quick_create" && qc.CodeVerification
}

// quickCreateContext mirrors the project references in service.QuickCreateContext.
type quickCreateContext struct {
	CodeVerification bool   `json:"code_verification"`
	Type             string `json:"type"`
	ProjectID        string `json:"project_id"`
	ParentIssueID    string `json:"parent_issue_id"`
}

// taskRefs names what decides a run's projects: its issue or, for a quick
// create, the parent issue; the project a quick create was given; or its
// autopilot run. A chat run names nothing: its session decides.
type taskRefs struct {
	issueID, projectID, autopilotRunID pgtype.UUID
}

func refsOf(task db.AgentTaskQueue) (refs taskRefs) {
	switch {
	case task.IssueID.Valid:
		refs.issueID = task.IssueID
	case task.ChatSessionID.Valid:
	case task.AutopilotRunID.Valid:
		refs.autopilotRunID = task.AutopilotRunID
	default:
		var qc quickCreateContext
		if len(task.Context) == 0 || json.Unmarshal(task.Context, &qc) != nil || qc.Type != "quick_create" {
			return refs
		}
		if id, err := util.ParseUUID(qc.ProjectID); err == nil {
			refs.projectID = id
		}
		if id, err := util.ParseUUID(qc.ParentIssueID); err == nil {
			refs.issueID = id
		}
	}
	return refs
}

// TaskProjects returns the projects whose content a run reads. A viewer must
// see every project to read or stop the run. Chat routes check the creator.
func TaskProjects(ctx context.Context, q TaskQuerier, task db.AgentTaskQueue) ([]pgtype.UUID, error) {
	projects, err := TasksProjects(ctx, q, []db.AgentTaskQueue{task})
	if err != nil {
		return nil, err
	}
	return projects[0], nil
}

// TasksProjects resolves a page of runs in batches by source. Results follow the input order.
// A run whose own issue no longer exists gets Unresolved: deleting an issue
// deletes its runs, so such a run comes from a replica that has not caught up,
// and the project it was in is unknown.
func TasksProjects(ctx context.Context, q TaskQuerier, tasks []db.AgentTaskQueue) ([][]pgtype.UUID, error) {
	projects := make([][]pgtype.UUID, len(tasks))
	issues := make([]pgtype.UUID, len(tasks))
	runs := make([]pgtype.UUID, len(tasks))
	issueSet := map[pgtype.UUID]struct{}{}
	runSet := map[pgtype.UUID]struct{}{}
	var verificationIDs []pgtype.UUID
	for i, task := range tasks {
		if IsCodeVerificationTask(task) {
			verificationIDs = append(verificationIDs, task.ID)
			projects[i] = []pgtype.UUID{unavailableVerificationSource}
			continue
		}
		refs := refsOf(task)
		issues[i], runs[i] = refs.issueID, refs.autopilotRunID
		if refs.projectID.Valid {
			projects[i] = append(projects[i], refs.projectID)
		}
		if runs[i].Valid {
			runSet[runs[i]] = struct{}{}
		}
		if issues[i].Valid {
			issueSet[issues[i]] = struct{}{}
		}
	}
	issueProjects := map[pgtype.UUID]pgtype.UUID{}
	if len(issueSet) > 0 {
		ids := make([]pgtype.UUID, 0, len(issueSet))
		for id := range issueSet {
			ids = append(ids, id)
		}
		rows, err := q.ListIssueProjectIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			issueProjects[row.ID] = row.ProjectID
		}
	}
	runProjects := map[pgtype.UUID]pgtype.UUID{}
	if len(runSet) > 0 {
		ids := make([]pgtype.UUID, 0, len(runSet))
		for id := range runSet {
			ids = append(ids, id)
		}
		rows, err := q.ListAutopilotRunProjectIDs(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			runProjects[row.ID] = row.ProjectID
		}
	}
	for i, task := range tasks {
		if projectID, found := issueProjects[issues[i]]; projectID.Valid {
			projects[i] = append(projects[i], projectID)
		} else if !found && task.IssueID.Valid {
			projects[i] = append(projects[i], Unresolved)
		}
		if projectID := runProjects[runs[i]]; projectID.Valid {
			projects[i] = append(projects[i], projectID)
		}
	}
	if len(verificationIDs) > 0 {
		rows, err := q.ListCodeVerificationTaskProjects(ctx, verificationIDs)
		if err != nil {
			return nil, err
		}
		byTask := make(map[pgtype.UUID]pgtype.UUID, len(rows))
		for _, row := range rows {
			byTask[row.ID] = row.ProjectID
		}
		for i, task := range tasks {
			if project, ok := byTask[task.ID]; ok {
				projects[i] = []pgtype.UUID{project}
			}
		}
	}
	var docIDs []pgtype.UUID
	for _, task := range tasks {
		if task.DocID.Valid {
			docIDs = append(docIDs, task.DocID)
		}
	}
	if len(docIDs) > 0 {
		rows, err := q.ListDocProjectIDs(ctx, docIDs)
		if err != nil {
			return nil, err
		}
		byDoc := map[pgtype.UUID]pgtype.UUID{}
		for _, row := range rows {
			byDoc[row.ID] = row.ProjectID
		}
		for i, task := range tasks {
			if !task.DocID.Valid {
				continue
			}
			project, found := byDoc[task.DocID]
			if !found {
				project = Unresolved
			}
			if project.Valid {
				projects[i] = append(projects[i], project)
			}
		}
	}
	return projects, nil
}

// unavailableVerificationSource denies a run whose source can no longer be read,
// even to a viewer with access to every current project.
var unavailableVerificationSource = pgtype.UUID{Bytes: [16]byte{0xff}, Valid: true}

// CanSeeProjects reports whether every listed project is visible.
func (h Hidden) CanSeeProjects(projectIDs []pgtype.UUID) bool {
	for _, id := range projectIDs {
		if id == unavailableVerificationSource || !h.CanSeeProject(id) {
			return false
		}
	}
	return true
}
