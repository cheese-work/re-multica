package handler

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// blockedWaitFixture is an in-progress issue an agent's run is working on.
type blockedWaitFixture struct {
	agentID, taskID, issueID string
}

func newBlockedWaitFixture(t *testing.T, title string) blockedWaitFixture {
	t.Helper()
	agentID := seededReadyAgentID(t)
	var runtimeID string
	dbfx.QueryRow(t, `SELECT runtime_id::text FROM agent WHERE id = $1`, agentID).Scan(&runtimeID)
	issueID := dbfx.Issue(t, title, testutil.Cols{"status": "in_progress"})
	dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, issueID)
	dbfx.Cleanup(t, `DELETE FROM issue_wakeup WHERE issue_id = $1`, issueID)
	dbfx.Cleanup(t, `DELETE FROM issue_blocker WHERE issue_id = $1`, issueID)
	dbfx.Cleanup(t, `DELETE FROM comment WHERE issue_id = $1`, issueID)
	dbfx.Cleanup(t, `DELETE FROM activity_log WHERE issue_id = $1`, issueID)
	taskID := dbfx.Task(t, agentID, testutil.Cols{
		"runtime_id": runtimeID, "issue_id": issueID, "status": "running", "started_at": testutil.Raw("now()"),
	})
	return blockedWaitFixture{agentID: agentID, taskID: taskID, issueID: issueID}
}

func (f blockedWaitFixture) addBlocker(t *testing.T, blockerStatus string) string {
	t.Helper()
	blocker := dbfx.Issue(t, "blocked wait blocker", testutil.Cols{"status": blockerStatus})
	dbfx.Exec(t, `INSERT INTO issue_blocker (workspace_id, issue_id, blocker_issue_id, created_by_type, created_by_id)
		VALUES ($1, $2, $3, 'member', $4)`, testWorkspaceID, f.issueID, blocker, testUserID)
	return blocker
}

func (f blockedWaitFixture) addConditionWakeup(t *testing.T, enabled bool) {
	t.Helper()
	dbfx.Exec(t, `INSERT INTO issue_wakeup (id, workspace_id, issue_id, agent_id, created_by, instruction, kind, mode, event_types, condition, enabled)
		VALUES (gen_random_uuid(), $1, $2, $3, $4, 'resume when review lands', 'event', 'once', '{}',
		        '{"type":"issue_field","field":"status","value":"in_review"}'::jsonb, $5)`,
		testWorkspaceID, f.issueID, f.agentID, testUserID, enabled)
}

func (f blockedWaitFixture) addQuestion(t *testing.T, answered bool) {
	t.Helper()
	cols := testutil.Cols{
		"author_type": "agent", "author_id": f.agentID, "type": "comment",
		"question": `{"questions":[{"id":"scope","question":"Which scope?","options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}]}`,
	}
	if answered {
		cols["question_answered_at"] = testutil.Raw("now()")
	}
	dbfx.Comment(t, f.issueID, "Which scope should this cover?", cols)
}

func (f blockedWaitFixture) moveToBlocked(t *testing.T, extra map[string]any) *testutil.Response {
	t.Helper()
	body := map[string]any{"status": "blocked", "due_date": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "deadline_basis": "Check the typed wait in one hour"}
	for k, v := range extra {
		body[k] = v
	}
	return agentUpdateIssue(t, f.issueID, f.agentID, f.taskID, body)
}

type blockedWaitBatch struct {
	Updated int                `json:"updated"`
	Results []batchIssueResult `json:"results"`
}

// batchToBlocked moves the issue to blocked as the agent's run through the batch
// endpoint. updates adds to the field update, top to the request itself.
func (f blockedWaitFixture) batchToBlocked(t *testing.T, updates, top map[string]any) blockedWaitBatch {
	t.Helper()
	fields := map[string]any{"status": "blocked", "due_date": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "deadline_basis": "Check the typed wait in one hour"}
	for k, v := range updates {
		fields[k] = v
	}
	body := map[string]any{"issue_ids": []string{f.issueID}, "updates": fields}
	for k, v := range top {
		body[k] = v
	}
	req := newRequest(http.MethodPost, "/api/issues/batch?workspace_id="+testWorkspaceID, body)
	req.Header.Set("X-Actor-Source", "task_token")
	req.Header.Set("X-Agent-ID", f.agentID)
	req.Header.Set("X-Task-ID", f.taskID)
	var resp blockedWaitBatch
	testutil.Call(t, testHandler.BatchUpdateIssues, req).Want(http.StatusOK).JSON(&resp)
	return resp
}

func (f blockedWaitFixture) wantBatchRefused(t *testing.T, resp blockedWaitBatch) {
	t.Helper()
	if resp.Updated != 0 || len(resp.Results) != 1 || resp.Results[0].Code != "blocked_without_typed_wait" ||
		!strings.Contains(resp.Results[0].Message, "blocked_by") {
		t.Fatalf("batch result = %+v", resp)
	}
}

func (f blockedWaitFixture) wantStatus(t *testing.T, want string) {
	t.Helper()
	if status, _, _ := issueStatusAndAssignee(t, f.issueID); status != want {
		t.Fatalf("status = %q, want %q", status, want)
	}
}

// RC-316: an agent that parks an issue in blocked must leave a wait the
// platform tracks. A comment saying what it waits on is not one: nothing
// resumes the issue when that wait ends.
func TestAgentMoveToBlockedNeedsTypedWait(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	seedTestCatalog(t)

	t.Run("a comment alone is refused", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: comment only")
		commentOn(t, f.issueID, "Blocked: waiting for the review to land.", f.agentID, f.taskID)
		body := f.moveToBlocked(t, nil).Want(http.StatusUnprocessableEntity).Map()
		msg, _ := body["error"].(string)
		for _, want := range []string{"blocked_by", "--until-*", "decision card"} {
			if !strings.Contains(msg, want) {
				t.Fatalf("refusal %q is missing %q", msg, want)
			}
		}
		if body["code"] != "blocked_without_typed_wait" {
			t.Fatalf("code = %v, want blocked_without_typed_wait", body["code"])
		}
		f.wantStatus(t, "in_progress")
	})

	t.Run("an open blocker passes", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: open blocker")
		f.addBlocker(t, "in_progress")
		f.moveToBlocked(t, nil).Want(http.StatusOK)
		f.wantStatus(t, "blocked")
	})

	t.Run("a closed blocker is not a wait", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: closed blocker")
		f.addBlocker(t, "done")
		f.moveToBlocked(t, nil).Want(http.StatusUnprocessableEntity)
		f.wantStatus(t, "in_progress")
	})

	t.Run("a blocker added in the same request passes", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: same request")
		blocker := dbfx.Issue(t, "blocked wait same-request blocker", testutil.Cols{"status": "todo"})
		f.moveToBlocked(t, map[string]any{"blocked_by": []string{blocker}}).Want(http.StatusOK)
		f.wantStatus(t, "blocked")
	})

	t.Run("an enabled condition wakeup passes", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: condition wakeup")
		f.addConditionWakeup(t, true)
		f.moveToBlocked(t, nil).Want(http.StatusOK)
		f.wantStatus(t, "blocked")
	})

	t.Run("a disabled condition wakeup is not a wait", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: disabled wakeup")
		f.addConditionWakeup(t, false)
		f.moveToBlocked(t, nil).Want(http.StatusUnprocessableEntity)
	})

	t.Run("a system rule is not a wait", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: system rule")
		dbfx.Exec(t, `INSERT INTO issue_wakeup (id, workspace_id, issue_id, instruction, kind, mode, event_types, condition, enabled, system_rule)
			VALUES (gen_random_uuid(), $1, $2, '', 'event', 'continuous', '{}', '{"type":"children_done"}'::jsonb, true, 'child_done')`,
			testWorkspaceID, f.issueID)
		f.moveToBlocked(t, nil).Want(http.StatusUnprocessableEntity)
	})

	t.Run("an open question passes", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: open question")
		f.addQuestion(t, false)
		f.moveToBlocked(t, nil).Want(http.StatusOK)
		f.wantStatus(t, "blocked")
	})

	t.Run("an answered question is not a wait", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: answered question")
		f.addQuestion(t, true)
		f.moveToBlocked(t, nil).Want(http.StatusUnprocessableEntity)
	})

	t.Run("a member move is unchanged", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: member")
		updateIssueForTest(t, f.issueID, map[string]any{"status": "blocked"}).Want(http.StatusOK)
		f.wantStatus(t, "blocked")
		// Already blocked is not a move into blocked: the run may still edit it.
		f.moveToBlocked(t, map[string]any{"title": "blocked wait: member, renamed"}).Want(http.StatusOK)
	})

	t.Run("a batch move skips the issue with the same hint", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: batch")
		f.wantBatchRefused(t, f.batchToBlocked(t, nil, nil))
		f.wantStatus(t, "in_progress")
		// A dry run predicts the same refusal.
		f.wantBatchRefused(t, f.batchToBlocked(t, nil, map[string]any{"dry_run": true}))
	})

	t.Run("a batch move with a label change writes neither", func(t *testing.T) {
		f := newBlockedWaitFixture(t, "blocked wait: batch labels")
		var labelID string
		dbfx.QueryRow(t, `INSERT INTO issue_label (workspace_id, name, color) VALUES ($1, $2, '#ef4444') RETURNING id::text`,
			testWorkspaceID, "blocked wait "+f.issueID).Scan(&labelID)
		dbfx.Cleanup(t, `DELETE FROM issue_label WHERE id = $1`, labelID)
		dbfx.Cleanup(t, `DELETE FROM issue_to_label WHERE issue_id = $1`, f.issueID)
		f.wantBatchRefused(t, f.batchToBlocked(t, nil, map[string]any{"labels": map[string]any{"add": []string{labelID}}}))
		f.wantStatus(t, "in_progress")
		if n := dbfx.Count(t, `SELECT count(*) FROM issue_to_label WHERE issue_id = $1`, f.issueID); n != 0 {
			t.Fatalf("labels attached = %d, want 0", n)
		}
	})

	// The waits that count are the ones the request leaves behind, not the ones
	// it found.
	for _, tc := range []struct {
		name    string
		setup   func(*testing.T, blockedWaitFixture) map[string]any
		refused bool
		// blockers is the number of edges after the request.
		blockers int
	}{
		{"adding a closed blocker", func(t *testing.T, f blockedWaitFixture) map[string]any {
			return map[string]any{"blocked_by": []string{dbfx.Issue(t, "blocked wait finished blocker", testutil.Cols{"status": "done"})}}
		}, true, 0},
		{"removing the last open blocker", func(t *testing.T, f blockedWaitFixture) map[string]any {
			return map[string]any{"remove_blocked_by": []string{f.addBlocker(t, "in_progress")}}
		}, true, 1},
		{"adding an open blocker", func(t *testing.T, f blockedWaitFixture) map[string]any {
			return map[string]any{"blocked_by": []string{dbfx.Issue(t, "blocked wait open blocker", testutil.Cols{"status": "todo"})}}
		}, false, 1},
		{"removing one of two open blockers", func(t *testing.T, f blockedWaitFixture) map[string]any {
			f.addBlocker(t, "in_progress")
			return map[string]any{"remove_blocked_by": []string{f.addBlocker(t, "todo")}}
		}, false, 1},
	} {
		for _, path := range []string{"single", "batch"} {
			t.Run(tc.name+", "+path, func(t *testing.T) {
				f := newBlockedWaitFixture(t, "blocked wait: "+tc.name+" "+path)
				edit := tc.setup(t, f)
				switch {
				case path == "single" && tc.refused:
					f.moveToBlocked(t, edit).Want(http.StatusUnprocessableEntity)
				case path == "single":
					f.moveToBlocked(t, edit).Want(http.StatusOK)
				case tc.refused:
					f.wantBatchRefused(t, f.batchToBlocked(t, edit, nil))
				default:
					if resp := f.batchToBlocked(t, edit, nil); resp.Updated != 1 {
						t.Fatalf("batch result = %+v", resp)
					}
				}
				want := "blocked"
				if tc.refused {
					want = "in_progress"
				}
				f.wantStatus(t, want)
				if n := dbfx.Count(t, `SELECT count(*) FROM issue_blocker WHERE issue_id = $1`, f.issueID); n != tc.blockers {
					t.Fatalf("blocker edges = %d, want %d", n, tc.blockers)
				}
			})
		}
	}
}
