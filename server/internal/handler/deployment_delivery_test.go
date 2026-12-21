package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Deployment delivery (RC-308 PR 2). A recorded deployment marks each merged
// pull request whose merge commit the deployed commit contains, and a
// "deployed" wakeup condition holds once every merged pull request linked to
// the issue is marked for its environment.

// fakeDeployAncestry answers MergedInto from a table of repo@deployed_sha
// pairs that contain the repo's merge commit.
type fakeDeployAncestry struct {
	contains map[string]bool
	calls    int
}

func (f *fakeDeployAncestry) MergedInto(_ context.Context, _ int64, _, repo string, _ int32, deployedSHA string) (string, bool, error) {
	f.calls++
	return "merge-" + repo, f.contains[repo+"@"+deployedSHA], nil
}

func useDeployAncestryForTest(t *testing.T, f *fakeDeployAncestry) {
	t.Helper()
	previous, previousRun := testHandler.DeployAncestry, runDeploymentRecord
	testHandler.DeployAncestry = f
	// The webhook records in the background; run it inline here.
	runDeploymentRecord = func(fn func()) { fn() }
	t.Cleanup(func() { testHandler.DeployAncestry, runDeploymentRecord = previous, previousRun })
}

// mergedPRForDeployTest links a merged pull request in acme/repo, owned by the
// given GitHub App installation, to issue.
func mergedPRForDeployTest(t *testing.T, issue string, installationID int64, repo string) pgtype.UUID {
	t.Helper()
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	pr, err := testHandler.Queries.UpsertGitHubPullRequest(context.Background(), db.UpsertGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: installationID, RepoOwner: "acme", RepoName: repo,
		PrNumber: 7, Title: "merged work", State: "merged", HtmlUrl: "https://github.com/acme/" + repo + "/pull/7",
		MergedAt: now, PrCreatedAt: now, PrUpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("upsert pr: %v", err)
	}
	dbfx.Cleanup(t, `DELETE FROM github_pull_request WHERE id = $1`, pr.ID)
	dbfx.Cleanup(t, `DELETE FROM issue_pull_request WHERE pull_request_id = $1`, pr.ID)
	if _, err := testHandler.Queries.LinkIssueToPullRequest(context.Background(), db.LinkIssueToPullRequestParams{IssueID: parseUUID(issue), PullRequestID: pr.ID}); err != nil {
		t.Fatalf("link: %v", err)
	}
	return pr.ID
}

func deployedWaitForTest(t *testing.T, issue, agent string) db.IssueWakeup {
	t.Helper()
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	w, err := svc.Create(context.Background(), parseUUID(issue), parseUUID(testUserID), pgtype.UUID{}, service.WakeupInput{
		AgentID: agent, Kind: "event", Instruction: "verify the live deployment",
		Condition: json.RawMessage(`{"type":"deployed","environment":"live"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// tickWakeupForTest evaluates the rule now instead of at its next poll.
func tickWakeupForTest(t *testing.T, w db.IssueWakeup) {
	t.Helper()
	dbfx.Exec(t, `UPDATE issue_wakeup SET next_fire_at = now() - interval '1 second' WHERE id = $1 AND enabled`, w.ID)
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	if err := svc.TickWorkspaces(context.Background(), parseUUID(testWorkspaceID)); err != nil {
		t.Fatal(err)
	}
}

func wakeupRunsForTest(t *testing.T, w db.IssueWakeup) []db.AgentTaskQueue {
	t.Helper()
	var runs []db.AgentTaskQueue
	for _, task := range issueTasksForTest(t, uuidToString(w.IssueID)) {
		var ctx map[string]any
		_ = json.Unmarshal(task.Context, &ctx)
		if ctx["wakeup_id"] == uuidToString(w.ID) {
			runs = append(runs, task)
		}
	}
	return runs
}

func recordDeploymentForTest(t *testing.T, repo, sha string) []int32 {
	t.Helper()
	req := newRequest("POST", "/api/deployments/record", map[string]any{"repository": "acme/" + repo, "environment": "live", "sha": sha})
	var resp RecordDeploymentResponse
	testutil.Call(t, testHandler.RecordDeployment, req).Want(http.StatusOK).JSON(&resp)
	return resp.Recorded
}

func deployTestIssue(t *testing.T, title string) string {
	t.Helper()
	issue := dbfx.Issue(t, title, testutil.Cols{"status": "in_review"})
	dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
	dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issue)
	return issue
}

func TestDeployedConditionWakesOnlyAfterEveryMergedPRIsDeployed(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	suffix := workflowTestSuffix()
	web, api := "web-"+suffix, "api-"+suffix
	ancestry := &fakeDeployAncestry{contains: map[string]bool{web + "@sha-new": true, web + "@sha-later": true, api + "@sha-api": true}}
	useDeployAncestryForTest(t, ancestry)

	issue := deployTestIssue(t, "deployed condition")
	mergedPRForDeployTest(t, issue, 1, web)
	mergedPRForDeployTest(t, issue, 1, api)
	wait := deployedWaitForTest(t, issue, agent)

	tickWakeupForTest(t, wait)
	if n := len(wakeupRunsForTest(t, wait)); n != 0 {
		t.Fatalf("woke %d times before any deployment", n)
	}
	var lastError *string
	dbfx.QueryRow(t, `SELECT last_error FROM issue_wakeup WHERE id = $1`, wait.ID).Scan(&lastError)
	if lastError == nil || !strings.Contains(*lastError, "deployment") {
		t.Fatalf("last_error = %v, want a pending-deployment diagnostic", lastError)
	}

	// A deployment from an older commit does not contain the merge.
	if got := recordDeploymentForTest(t, web, "sha-old"); len(got) != 0 {
		t.Fatalf("recorded %v for a deployment without the merge", got)
	}
	if got := recordDeploymentForTest(t, web, "sha-new"); len(got) != 1 || got[0] != 7 {
		t.Fatalf("recorded %v, want web#7", got)
	}
	tickWakeupForTest(t, wait)
	if n := len(wakeupRunsForTest(t, wait)); n != 0 {
		t.Fatalf("woke %d times with the api repo not yet deployed", n)
	}

	if got := recordDeploymentForTest(t, api, "sha-api"); len(got) != 1 {
		t.Fatalf("recorded %v, want api#7", got)
	}
	tickWakeupForTest(t, wait)
	if n := len(wakeupRunsForTest(t, wait)); n != 1 {
		t.Fatalf("woke %d times after both repos deployed, want 1", n)
	}

	// Recording is idempotent: a later deployment neither checks nor wakes again.
	calls := ancestry.calls
	if got := recordDeploymentForTest(t, web, "sha-later"); len(got) != 0 || ancestry.calls != calls {
		t.Fatalf("re-recorded %v with %d new ancestry checks", got, ancestry.calls-calls)
	}
	tickWakeupForTest(t, wait)
	if n := len(wakeupRunsForTest(t, wait)); n != 1 {
		t.Fatalf("woke %d times after a repeat deployment, want 1", n)
	}
}

func TestDeployedConditionRejectsBadEnvironment(t *testing.T) {
	issue := deployTestIssue(t, "deployed bad env")
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	_, err := svc.Create(context.Background(), parseUUID(issue), parseUUID(testUserID), pgtype.UUID{}, service.WakeupInput{
		AgentID: seededReadyAgentID(t), Kind: "event", Instruction: "x",
		Condition: json.RawMessage(`{"type":"deployed","environment":"Live Prod!"}`),
	})
	if err == nil {
		t.Fatal("accepted an invalid environment")
	}
}

func TestRecordDeploymentValidatesInput(t *testing.T) {
	useDeployAncestryForTest(t, &fakeDeployAncestry{})
	for _, body := range []map[string]any{
		{"repository": "acme", "environment": "live", "sha": "abc"},
		{"repository": "acme/web", "environment": "live", "sha": ""},
		{"repository": "acme/web", "environment": "Live Prod!", "sha": "abc"},
	} {
		req := newRequest("POST", "/api/deployments/record", body)
		testutil.Call(t, testHandler.RecordDeployment, req).Want(http.StatusBadRequest)
	}
}

func fireDeploymentStatusWebhook(t *testing.T, secret string, installationID int64, repo, sha, state string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{
		"action":            "created",
		"deployment_status": map[string]any{"state": state, "environment": "live"},
		"deployment":        map[string]any{"sha": sha, "environment": "live"},
		"repository":        map[string]any{"name": repo, "owner": map[string]any{"login": "acme"}},
		"installation":      map[string]any{"id": installationID},
	})
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	req := httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader(raw))
	req.Header.Set("X-GitHub-Event", "deployment_status")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	testutil.Call(t, testHandler.HandleGitHubWebhook, req).Want(http.StatusAccepted)
}

func TestGitHubDeploymentStatusWebhookRecordsSuccessfulDeployments(t *testing.T) {
	const secret = "deployment-status-secret"
	const installationID int64 = 31400314
	t.Setenv("GITHUB_WEBHOOK_SECRET", secret)
	repo := "svc-" + workflowTestSuffix()
	useDeployAncestryForTest(t, &fakeDeployAncestry{contains: map[string]bool{repo + "@sha-1": true}})
	if _, err := testHandler.Queries.CreateGitHubInstallation(context.Background(), db.CreateGitHubInstallationParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: installationID, AccountLogin: "acme", AccountType: "Organization",
	}); err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, `DELETE FROM github_installation WHERE installation_id = $1`, installationID)
	issue := deployTestIssue(t, "deployment webhook")
	pr := mergedPRForDeployTest(t, issue, installationID, repo)

	deployedSHA := func() string {
		var sha *string
		dbfx.QueryRow(t, `SELECT deployments->'live'->>'sha' FROM github_pull_request WHERE id = $1`, pr).Scan(&sha)
		if sha == nil {
			return ""
		}
		return *sha
	}
	fireDeploymentStatusWebhook(t, secret, installationID, repo, "sha-1", "failure")
	if got := deployedSHA(); got != "" {
		t.Fatalf("a failed deployment was recorded as %q", got)
	}
	fireDeploymentStatusWebhook(t, secret, installationID, repo, "sha-1", "success")
	if got := deployedSHA(); got != "sha-1" {
		t.Fatalf("deployed sha = %q, want sha-1", got)
	}
}

// With the delivery gate on, a merged wait registered by a run on an earlier
// step starts its run on the step the merge entered, so that run can move the
// issue on (RC-308 review of PR 1). Gate off keeps the registering run's step.
func TestMergedWaitRunBindsToEnteredStepUnderDeliveryGate(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	setWorkspacePRMergeStatusForTest(t, "in_review")
	plain := createWorkflowTestProject(t, "Merge bind "+workflowTestSuffix())
	setProjectWorkflow(t, plain, map[string]any{"workflow_id": createTestWorkflow(t, "Merge bind plain "+workflowTestSuffix(), "in_progress", "in_review").ID}).Want(http.StatusOK)

	for _, tc := range []struct {
		gate bool
		want string
	}{{false, "in_progress"}, {true, "in_review"}} {
		setDeliveryGateForTest(t, tc.gate)
		issue := dbfx.Issue(t, "merge bind", testutil.Cols{"project_id": plain, "status": "in_progress"})
		dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
		dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issue)
		earlier := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": testRuntimeID, "status": "completed", "workflow_step": "in_progress"})
		wait := mergedWaitForTest(t, issue, agent, parseUUID(earlier))

		mergeLinkedPRs(t, issue)
		tickWakeupForTest(t, wait)

		runs := wakeupRunsForTest(t, wait)
		if len(runs) != 1 || runs[0].WorkflowStep.String != tc.want {
			t.Fatalf("gate=%v: merged wait runs = %+v, want one on %s", tc.gate, runs, tc.want)
		}
	}
}
