package handler

import (
	"encoding/json"

	"slices"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/experiencecard"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestClaimExperienceCardsAudience(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	var settings []byte
	dbfx.QueryRow(t, "SELECT settings FROM workspace WHERE id = $1", testWorkspaceID).Scan(&settings)
	t.Cleanup(func() {
		dbfx.Exec(t, "UPDATE workspace SET settings = $1 WHERE id = $2", settings, testWorkspaceID)
	})
	dbfx.Exec(t, "UPDATE workspace SET settings = '{}' WHERE id = $1", testWorkspaceID)

	q := dbfx.Project(t, "Experience Q")
	w := dbfx.Project(t, "Experience W")
	private := dbfx.Project(t, "Experience private", testutil.Cols{"visibility": "private"})
	guest := dbfx.User(t, "Experience guest", "experience-guest@example.test")
	dbfx.Member(t, testWorkspaceID, guest, "guest")
	dbfx.InsertNoID(t, "project_member", testutil.Cols{"project_id": q, "workspace_id": testWorkspaceID, "user_id": guest}, "project_id = $1 AND user_id = $2", q, guest)

	originator := dbfx.User(t, "Experience member", "experience-member@example.test")
	dbfx.Member(t, testWorkspaceID, originator, "member")
	dbfx.InsertNoID(t, "project_member", testutil.Cols{"project_id": private, "workspace_id": testWorkspaceID, "user_id": originator}, "project_id = $1 AND user_id = $2", private, originator)
	dbfx.InsertNoID(t, "project_member", testutil.Cols{"project_id": private, "workspace_id": testWorkspaceID, "user_id": testUserID}, "project_id = $1 AND user_id = $2", private, testUserID)

	createSource := func(label string, project any) string {
		card := experienceExample()
		card.Tried = label
		card.AppliesTo = []experiencecard.Scope{{Kind: "path", Value: "server/experience.go"}}
		raw, err := json.Marshal(storedExperienceCard{Card: card})
		if err != nil {
			t.Fatal(err)
		}
		return dbfx.Issue(t, label, testutil.Cols{"project_id": project, "status": "done", "experience_card": raw})
	}
	inQ := createSource("same project", q)
	inW := createSource("cross project", w)
	noProject := createSource("projectless", nil)
	inPrivate := createSource("private card marker", private)

	runtimeID := createClaimReclaimRuntime(t, t.Context(), "Experience brief runtime")
	agentID, target := createClaimReclaimAgentAndIssue(t, t.Context(), runtimeID, "Experience brief agent")
	claim := func(project string, want ...string) string {
		t.Helper()
		dbfx.Exec(t, "UPDATE issue SET title = 'Change server/experience.go', project_id = $1 WHERE id = $2", project, target)
		taskID, _ := createCommentTriggeredClaimTask(t, t.Context(), agentID, runtimeID, target, nil)
		dbfx.Exec(t, "UPDATE agent_task_queue SET originator_user_id = $1, accountable_user_id = $1 WHERE id = $2", originator, taskID)
		code, task, body := claimTaskForTest(t, runtimeID)
		if code != 200 || task == nil || task.ID != taskID {
			t.Fatalf("claim %d: %s", code, body)
		}
		var ids []string
		for _, item := range task.ExperienceCards {
			ids = append(ids, item.IssueID)
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Fatalf("claim cards = %v, want %v", ids, want)
		}
		dbfx.Exec(t, "UPDATE agent_task_queue SET status = 'completed' WHERE id = $1", taskID)
		return body
	}

	claim(q)
	dbfx.Exec(t, "UPDATE workspace SET settings = '{\"experience_start_gate\":true}' WHERE id = $1", testWorkspaceID)
	body := claim(q, inQ)
	for _, hidden := range []string{inW, noProject, inPrivate, "cross project", "projectless", "private card marker"} {
		if strings.Contains(body, hidden) {
			t.Fatalf("guest-visible claim leaked %q", hidden)
		}
	}

	dbfx.Exec(t, "DELETE FROM project_member WHERE project_id = $1 AND user_id = $2", q, guest)
	claim(q, inQ, inW, noProject)
	// The run can read the private project. Its card is eligible there.
	dbfx.Exec(t, "UPDATE issue SET status = 'in_progress' WHERE id IN ($1, $2, $3)", inQ, inW, noProject)
	claim(private, inPrivate)
}

func TestExperienceReviewExcludesEarlierWritesBySubmissionAuthor(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	runtimeID := createClaimReclaimRuntime(t, t.Context(), "Experience review runtime")
	agentID, _ := createClaimReclaimAgentAndIssue(t, t.Context(), runtimeID, "Experience review author")
	workspaceID := parseUUID(testWorkspaceID)
	agent, err := testHandler.Queries.GetAgentInWorkspace(t.Context(), db.GetAgentInWorkspaceParams{
		ID: parseUUID(agentID), WorkspaceID: workspaceID,
	})
	if err != nil {
		t.Fatal(err)
	}
	writers := []experienceWriter{{AgentID: agentID, RunID: "an earlier run"}}
	if experienceFitsReview(t.Context(), testHandler.Queries, workspaceID, writers, []string{agent.Name + " (Multica)"}) {
		t.Fatal("a different run by the submission author remained eligible")
	}
	if !experienceFitsReview(t.Context(), testHandler.Queries, workspaceID, writers, []string{"another agent (Multica)"}) {
		t.Fatal("unrelated writer was excluded")
	}
}
