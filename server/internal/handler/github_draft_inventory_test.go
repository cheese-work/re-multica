package handler

import (
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/draftcapacity"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestDraftProjectLinks(t *testing.T) {
	repo := draftcapacity.Repository{Owner: "example", Name: uuid.NewString()}
	project := dbfx.Project(t, "Draft ownership")
	issue := dbfx.Issue(t, "Held work", testutil.Cols{"project_id": project})
	second := dbfx.Issue(t, "Another linked issue", testutil.Cols{"project_id": project})
	var id string
	dbfx.QueryRow(t, `INSERT INTO github_pull_request
		(workspace_id, installation_id, repo_owner, repo_name, pr_number, title, state, html_url, pr_created_at, pr_updated_at)
		VALUES ($1, 0, 'Example', upper($2), 4, 'Test PR', 'open', 'https://example.test/pull/4', now(), now())
		RETURNING id`, testWorkspaceID, repo.Name).Scan(&id)
	dbfx.Cleanup(t, "DELETE FROM github_pull_request WHERE id = $1", id)
	for _, issueID := range []string{issue, second} {
		dbfx.InsertNoID(t, "issue_pull_request", testutil.Cols{"issue_id": issueID, "pull_request_id": id},
			"issue_id = $1 AND pull_request_id = $2", issueID, id)
	}
	scope := draftcapacity.Scope{Workspace: uuid.MustParse(testWorkspaceID), Project: uuid.MustParse(project)}
	got, err := testHandler.draftProjectLinks(t.Context(), scope, repo, []int32{4, 10})
	if err != nil || len(got) != 1 || len(got[4]) != 1 || got[4][0] != scope.Project {
		t.Fatalf("project links = %+v, err = %v", got, err)
	}
}
