package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const mainCIReplayLog = `2026-12-31T02:39:29.5870310Z --- FAIL: TestConnectorContract_ConnectRejectsInvalidKey (0.12s)
2026-12-31T02:39:29.5870651Z     --- FAIL: TestConnectorContract_ConnectRejectsInvalidKey/firebase-crashlytics (0.00s)
2026-12-31T02:39:29.5873575Z FAIL github.com/multica-ai/multica/server/internal/connectedapps 2.301s`

const mainCIReplayFailure = "go:github.com/multica-ai/multica/server/internal/connectedapps:TestConnectorContract_ConnectRejectsInvalidKey/firebase-crashlytics"

func TestMainCIFailureSignature(t *testing.T) {
	got := mainCIFingerprints([]byte(mainCIReplayLog), "backend-tests")
	if len(got) != 1 || got[0] != mainCIReplayFailure {
		t.Fatalf("fingerprints = %q, want only the failing subtest", got)
	}
	for _, sample := range []struct {
		file, job string
		want      []string
	}{
		{"job-164836823192.txt", "frontend-tests", []string{
			"vitest:modals/create-issue.test.tsx:CreateIssueModal > picks relations in place and excludes both the parent and previously added children",
		}},
		{"job-164830551674.txt", "backend-handler-tests (1/2)", []string{
			"go:github.com/multica-ai/multica/server/internal/handler:TestPreviewRejectionSurvivesOtherQuestionClosures/answer",
			"go:github.com/multica-ai/multica/server/internal/handler:TestPreviewRejectionSurvivesOtherQuestionClosures/dismiss",
			"go:github.com/multica-ai/multica/server/internal/handler:TestPreviewRejectionSurvivesOtherQuestionClosures/delete",
		}},
	} {
		t.Run(sample.job, func(t *testing.T) {
			log, err := os.ReadFile("testdata/main_ci/" + sample.file)
			if err != nil {
				t.Fatal(err)
			}
			if got := mainCIFingerprints(log, sample.job); !slices.Equal(got, sample.want) {
				t.Fatalf("fingerprints = %q, want %q", got, sample.want)
			}
		})
	}
}

func readMainCIReplay(t *testing.T, id int64, number int64) mainCIRun {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("testdata/main_ci/%d.json", id))
	if err != nil {
		t.Fatal(err)
	}
	var event mainCIWebhook
	if err := json.Unmarshal(b, &event); err != nil {
		t.Fatal(err)
	}
	event.Run.Number = number
	return event.Run
}

func TestMainCIIncidentReplay(t *testing.T) {
	base := testutil.New(testPool, testWorkspaceID, testUserID)
	ws := base.Workspace(t, "CI replay", "main-ci-incident-replay")
	fixture := testutil.New(testPool, ws, testUserID)
	projectID := fixture.Project(t, "Synthetic CI repair")
	agentID := fixture.Agent(t, "CI repair owner", "")
	project, err := testHandler.Queries.GetProjectInWorkspace(t.Context(), db.GetProjectInWorkspaceParams{ID: parseUUID(projectID), WorkspaceID: parseUUID(ws)})
	if err != nil {
		t.Fatal(err)
	}
	otherWS := base.Workspace(t, "Other CI workspace", "main-ci-other-workspace")
	for _, boundWS := range []string{otherWS, ws} {
		fixture.Insert(t, "github_installation", testutil.Cols{
			"workspace_id": boundWS, "installation_id": 1082530617,
			"account_login": "synthetic-ci", "account_type": "Organization",
			"connected_by_id": testUserID,
		})
	}
	memberID := fixture.Member(t, ws, testUserID, "member")
	_, denied, blocker, err := testHandler.mainCIInstallation(t.Context(), 1082530617, project.ID)
	if err != nil || denied.ID.Valid || blocker != mainCIConnectorDenied {
		t.Fatalf("installation connected by a regular member was allowed: %s %v", blocker, err)
	}
	if _, err := testHandler.Queries.UpdateMemberRole(t.Context(), db.UpdateMemberRoleParams{ID: parseUUID(memberID), Role: "admin"}); err != nil {
		t.Fatal(err)
	}
	installation, target, blocker, err := testHandler.mainCIInstallation(t.Context(), 1082530617, project.ID)
	if err != nil || installation.WorkspaceID != project.WorkspaceID || target.ID != project.ID || blocker != "" {
		t.Fatalf("shared installation did not select the repair project: %v", err)
	}
	if _, _, blocker, err := testHandler.mainCIInstallation(t.Context(), 1082530617, parseUUID(otherWS)); err != nil || blocker != mainCIProjectMissing {
		t.Fatalf("missing repair project: blocker = %q, err = %v", blocker, err)
	}
	red := readMainCIReplay(t, 52882572260, 2483)
	green := readMainCIReplay(t, 52989189401, 2698)
	deferred := readMainCIReplay(t, 52890861328, 2496)
	baseline := green
	baseline.ID, baseline.Number = 100, 2480
	baseline.Head, baseline.UpdatedAt = "ecf0d59793a2c6f67230f81e38b5b443f56c15b1", red.UpdatedAt.Add(-time.Hour)
	cancelled := green
	cancelled.ID, cancelled.Number, cancelled.Conclusion = 101, 2497, "cancelled"
	pr := red
	pr.ID, pr.Event, pr.Branch, pr.Head = 102, "pull_request", "fix-sample", strings.Repeat("b", 40)
	afterDone, afterCancel := red, red
	afterDone.ID, afterDone.Number = 103, red.Number+1
	afterCancel.ID, afterCancel.Number = 104, red.Number+2
	results := map[int64]mainCIRun{red.ID: red, green.ID: green, deferred.ID: deferred, baseline.ID: baseline, cancelled.ID: cancelled, afterDone.ID: afterDone, afterCancel.ID: afterCancel}
	validations := []mainCIRun{deferred, baseline}
	github := mainCIGitHub{
		get: func(ctx context.Context, path string, dest any) error {
			var value any
			var id int64
			var attempt int
			switch {
			case strings.HasPrefix(path, mainCIAPI+"/workflows/ci.yml/runs?branch="):
				value = map[string]any{"workflow_runs": validations}
			case path == mainCIPRRunPath(pr.Head):
				value = map[string]any{"workflow_runs": []any{struct {
					mainCIRun
					Pulls []map[string]int `json:"pull_requests"`
				}{mainCIRun: pr, Pulls: []map[string]int{{"number": 485}}}}}
			case strings.HasPrefix(path, "/repos/"+mainCIRepo+"/pulls?"):
				value = []map[string]any{{"number": 485, "head": map[string]string{"sha": pr.Head, "ref": pr.Branch}}}
			case strings.Contains(path, "/attempts/"):
				_, _ = fmt.Sscanf(path, mainCIAPI+"/runs/%d/attempts/%d/jobs", &id, &attempt)
				run := results[id]
				if id == pr.ID {
					run = pr
				}
				job := func(name, conclusion string, suffix int64) mainCIJob {
					return mainCIJob{ID: id*10 + suffix, RunID: id, Attempt: attempt, Name: name, Head: run.Head, Conclusion: conclusion}
				}
				jobs := []mainCIJob{job("backend", "success", 1), job("frontend", "success", 2)}
				switch id {
				case red.ID, pr.ID, afterDone.ID, afterCancel.ID:
					jobs[0].Conclusion = "failure"
					if attempt == 2 {
						jobs = jobs[:1]
					}
					jobs = append(jobs, job("backend-tests", "failure", 3))
				case deferred.ID:
					jobs[0].Conclusion, jobs[1].Conclusion = "skipped", "skipped"
				}
				value = map[string]any{"total_count": len(jobs), "jobs": jobs}
			default:
				_, _ = fmt.Sscanf(path, mainCIAPI+"/runs/%d", &id)
				if run, ok := results[id]; ok {
					value = run
				} else {
					return fmt.Errorf("unexpected GitHub path %s", path)
				}
			}
			body, err := json.Marshal(value)
			if err != nil {
				return err
			}
			return json.Unmarshal(body, dest)
		},
		logs: func(_ context.Context, id int64) ([]byte, error) {
			if !slices.Contains([]int64{red.ID*10 + 3, pr.ID*10 + 3, afterDone.ID*10 + 3, afterCancel.ID*10 + 3}, id) {
				return nil, fmt.Errorf("unexpected job log %d", id)
			}
			return []byte(mainCIReplayLog), nil
		},
	}
	deliver := func(run mainCIRun) {
		t.Helper()
		if err := testHandler.processMainCIIncident(t.Context(), github, run, project, parseUUID(testUserID), parseUUID(agentID)); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	assertIssues := func(want int) {
		t.Helper()
		fixture.QueryRow(t, `SELECT count(*) FROM issue WHERE workspace_id = $1`, ws).Scan(&count)
		if count != want {
			t.Fatalf("issues = %d, want %d", count, want)
		}
	}
	deliver(baseline)
	deliver(deferred)
	deliver(cancelled)
	assertIssues(0)
	deliver(red)
	deliver(red)
	rerun := red
	rerun.Attempt++
	results[red.ID] = rerun
	deliver(rerun)
	assertIssues(1)
	var issueID, description, priority string
	fixture.QueryRow(t, `SELECT id, description, priority FROM issue WHERE workspace_id = $1 AND project_id = $2`, ws, projectID).Scan(&issueID, &description, &priority)
	if priority != "urgent" || !strings.Contains(description, "TestConnectorContract") ||
		!strings.Contains(description, "ecf0d5979..94262c15a") || !strings.Contains(description, "/pull/485") {
		t.Fatalf("invalid repair issue (%s): %s", priority, description)
	}
	setStatus := func(status string) {
		t.Helper()
		if _, err := testHandler.Queries.UpdateIssueStatus(t.Context(), db.UpdateIssueStatusParams{
			ID: parseUUID(issueID), WorkspaceID: project.WorkspaceID, Status: status,
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertStatus := func(want string) {
		t.Helper()
		var status string
		fixture.QueryRow(t, `SELECT status FROM issue WHERE id = $1`, issueID).Scan(&status)
		if status != want {
			t.Fatalf("original issue status = %s, want %s", status, want)
		}
	}
	setStatus("done")
	deliver(rerun)
	assertStatus("done")
	deliver(afterDone)
	deliver(afterDone)
	assertStatus("todo")
	assertIssues(1)
	setStatus("cancelled")
	deliver(afterCancel)
	deliver(afterCancel)
	deliver(afterDone)
	assertStatus("cancelled")
	assertIssues(2)
	var successorID, successorDescription, prefix string
	var number int
	fixture.QueryRow(t, `SELECT issue_prefix FROM workspace WHERE id = $1`, ws).Scan(&prefix)
	fixture.QueryRow(t, `SELECT number FROM issue WHERE id = $1`, issueID).Scan(&number)
	fixture.QueryRow(t, `SELECT id, description FROM issue WHERE workspace_id = $1 AND status = 'todo' AND priority = 'urgent'`, ws).Scan(&successorID, &successorDescription)
	wantLink := fmt.Sprintf("/main-ci-incident-replay/issues/%s-%d", prefix, number)
	if successorID == "" || !strings.Contains(successorDescription, wantLink) {
		t.Fatalf("missing open successor with link %q: %s", wantLink, successorDescription)
	}
	issueID = successorID

	otherProject := fixture.Project(t, "Moved CI repair")
	if _, err := testPool.Exec(t.Context(), `UPDATE issue SET project_id = $1 WHERE id = $2`, otherProject, issueID); err != nil {
		t.Fatal(err)
	}
	validations = []mainCIRun{green, deferred, baseline}
	deliver(green)
	deliver(green)
	validations = []mainCIRun{deferred, baseline} // A stale workflow list cannot erase recorded recovery.
	deliver(afterCancel)
	assertIssues(2)
	fixture.QueryRow(t, `SELECT count(*) FROM comment WHERE issue_id = $1 AND content LIKE 'Main CI recovered.%'`, issueID).Scan(&count)
	if count != 1 {
		t.Fatalf("recovery notices = %d", count)
	}
	fixture.QueryRow(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id IN (SELECT id FROM issue WHERE workspace_id = $1)`, ws).Scan(&count)
	if count != 0 {
		t.Fatalf("model tasks = %d", count)
	}
}
