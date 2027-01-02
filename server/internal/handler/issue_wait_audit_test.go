package handler

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestIssueTransitionLogsIncompleteWait(t *testing.T) {
	for _, tc := range []struct {
		name, target           string
		active, batch, wantLog bool
	}{
		{name: "single", target: "in_progress", wantLog: true},
		{name: "batch", target: "in_progress", batch: true, wantLog: true},
		{name: "active run", target: "in_progress", active: true},
		{name: "backlog", target: "backlog"},
		{name: "unchanged", target: "in_review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := dbfx.Issue(t, "audit "+tc.name, testutil.Cols{"status": "in_review"})
			if tc.active {
				dbfx.Task(t, seededReadyAgentID(t), testutil.Cols{"issue_id": id, "runtime_id": testRuntimeID, "status": "running"})
			}
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(old)

			fields := map[string]any{"status": tc.target, "suppress_run": true}
			if tc.batch {
				testutil.Call(t, testHandler.BatchUpdateIssues, newRequest("POST", "/api/issues/batch?workspace_id="+testWorkspaceID,
					map[string]any{"issue_ids": []string{id}, "updates": fields})).Want(200)
			} else {
				resp := updateIssueForOutcome(t, id, fields)
				if resp.Status != tc.target {
					t.Fatalf("status = %q, want %q", resp.Status, tc.target)
				}
			}
			count := strings.Count(logs.String(), "issue transition would leave incomplete wait")
			if tc.wantLog {
				if count != 1 || !strings.Contains(logs.String(), "missing_end_event=true missing_owner=true missing_deadline=true") {
					t.Fatalf("want one audit naming all missing fields, got %s", logs.String())
				}
			} else if count != 0 {
				t.Fatalf("unexpected wait audit in %s", logs.String())
			}
		})
	}
}

func TestIssueTransitionHumanWaitNeedsDecisionCard(t *testing.T) {
	for _, hasCard := range []bool{false, true} {
		id := dbfx.Issue(t, "human wait audit", testutil.Cols{
			"status": "in_review", "assignee_type": "member", "assignee_id": testUserID,
			"due_date": testutil.Raw("CURRENT_DATE + 1"),
		})
		comment := testutil.Cols{"author_type": "agent", "author_id": seededReadyAgentID(t), "type": "comment"}
		if hasCard {
			comment["question"] = `{"questions":[{"id":"next","title":"Proceed?","options":[{"id":"yes","label":"Yes"},{"id":"no","label":"No"}]}]}`
		}
		dbfx.Comment(t, id, "Proceed?", comment)
		var logs bytes.Buffer
		func() {
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(old)
			updateIssueForOutcome(t, id, map[string]any{"status": "in_progress", "suppress_run": true})
		}()

		count := strings.Count(logs.String(), "issue transition would leave incomplete wait")
		if hasCard && count != 0 {
			t.Fatalf("open decision card should complete the wait: %s", logs.String())
		}
		if !hasCard && (count != 1 || !strings.Contains(logs.String(), "missing_end_event=true missing_owner=false missing_deadline=false")) {
			t.Fatalf("plain comment should leave only the end event missing: %s", logs.String())
		}
	}
}

func TestIssueTransitionAuditSurvivesDeniedRunNotice(t *testing.T) {
	agent := seededReadyAgentID(t)
	var runtimeID string
	dbfx.QueryRow(t, "SELECT runtime_id FROM agent WHERE id=$1", agent).Scan(&runtimeID)
	caller := dbfx.Agent(t, "wait audit caller", runtimeID)
	privateAgent := dbfx.Agent(t, "wait audit private agent", runtimeID)
	callerIssue := dbfx.Issue(t, "wait audit caller issue")
	callerTask := dbfx.Task(t, caller, testutil.Cols{"issue_id": callerIssue, "runtime_id": runtimeID, "status": "running"})
	id := dbfx.Issue(t, "wait audit denied promotion", testutil.Cols{
		"status": "backlog", "assignee_type": "agent", "assignee_id": privateAgent,
	})
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)

	var resp IssueResponse
	req := newRequest("PUT", "/api/issues/"+id, map[string]any{"status": "in_progress"})
	testutil.Call(t, testHandler.UpdateIssue, asRun(withURLParam(req, "id", id), caller, callerTask)).
		Want(200).JSON(&resp)
	wantRunOutcome(t, resp.RunOutcome, "agent", privateAgent, DispatchBlocked, ReasonInvocationNotAllowed)
	if count := strings.Count(logs.String(), "issue transition would leave incomplete wait"); count != 1 {
		t.Fatalf("expected one wait audit after invocation denial: %s", logs.String())
	}
}
