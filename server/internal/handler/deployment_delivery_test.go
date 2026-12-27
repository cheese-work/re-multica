package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

// Deployment delivery (RC-308 PR 2). A trusted deployment record stores the
// latest successful commit of a repository's environment. A sweep checks, for
// each merged pull request an enabled "deployed" wait depends on, whether that
// commit contains the merge, and the condition holds once every merged pull
// request linked to the issue is in its repository's latest deployment.

// fakeDeployAncestry answers MergedInto from a table of repo@deployed_sha
// pairs that contain the repo's merge commit. With fail set every check errors.
type fakeDeployAncestry struct {
	contains   map[string]bool
	fail       bool
	calls      int
	classes    map[string]string // delivery class by repo; absent is unreadable
	classified int
	onClassify func() // runs during each DeliveryClass call
}

func (f *fakeDeployAncestry) DeliveryClass(ctx context.Context, _ int64, _, repo string, _ int32) (string, error) {
	f.classified++
	if f.onClassify != nil {
		f.onClassify()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if class := f.classes[repo]; class != "" {
		return class, nil
	}
	return "", errors.New("no delivery rules")
}

func (f *fakeDeployAncestry) MergedInto(_ context.Context, _ int64, _, repo string, _ int32, deployedSHA string) (string, bool, error) {
	f.calls++
	if f.fail {
		return "", false, errors.New("compare unavailable")
	}
	return "merge-" + repo, f.contains[repo+"@"+deployedSHA], nil
}

func useDeployAncestryForTest(t *testing.T, f *fakeDeployAncestry) {
	t.Helper()
	previous := testHandler.DeployAncestry
	testHandler.DeployAncestry = f
	t.Cleanup(func() { testHandler.DeployAncestry = previous })
}

// mergedPRForDeployTest links merged pull request acme/repo#number, owned by
// the given GitHub App installation, to issue.
func mergedPRForDeployTest(t *testing.T, issue string, installationID int64, repo string, number int32) pgtype.UUID {
	t.Helper()
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	pr, err := testHandler.Queries.UpsertGitHubPullRequest(context.Background(), db.UpsertGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: installationID, RepoOwner: "acme", RepoName: repo,
		PrNumber: number, Title: "merged work", State: "merged", HtmlUrl: fmt.Sprintf("https://github.com/acme/%s/pull/%d", repo, number),
		MergedAt: now, PrCreatedAt: now, PrUpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("upsert pr: %v", err)
	}
	dbfx.Cleanup(t, `DELETE FROM github_pull_request WHERE id = $1`, pr.ID)
	dbfx.Cleanup(t, `DELETE FROM issue_pull_request WHERE pull_request_id = $1`, pr.ID)
	dbfx.Cleanup(t, `DELETE FROM github_deployment_state WHERE workspace_id = $1 AND repo_name = $2`, testWorkspaceID, repo)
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

// deployForTest records a deployment of repo at sha, sweeps the ancestry
// checks and evaluates the wait, returning its run count.
func deployForTest(t *testing.T, w db.IssueWakeup, repo, sha string) int {
	t.Helper()
	if err := testHandler.saveDeployment(context.Background(), parseUUID(testWorkspaceID), "acme", repo, "live", sha, time.Now(), time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	if err := testHandler.checkDeployments(context.Background()); err != nil {
		t.Fatal(err)
	}
	tickWakeupForTest(t, w)
	return len(wakeupRunsForTest(t, w))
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
	mergedPRForDeployTest(t, issue, 1, web, 7)
	mergedPRForDeployTest(t, issue, 1, api, 7)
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
	if n := deployForTest(t, wait, web, "sha-old"); n != 0 {
		t.Fatalf("woke %d times for a deployment without the merge", n)
	}
	if n := deployForTest(t, wait, web, "sha-new"); n != 0 {
		t.Fatalf("woke %d times with the api repo not yet deployed", n)
	}
	if n := deployForTest(t, wait, api, "sha-api"); n != 1 {
		t.Fatalf("woke %d times after both repos deployed, want 1", n)
	}
	// The fired rule waits on nothing more: a later deployment checks nothing.
	calls := ancestry.calls
	if n := deployForTest(t, wait, web, "sha-later"); n != 1 || ancestry.calls != calls {
		t.Fatalf("after a repeat deployment: %d runs, %d new ancestry checks", n, ancestry.calls-calls)
	}
}

// A rollback replaces the repository's latest deployment, so a merge it no
// longer contains is not live even though an earlier deployment had it.
func TestDeployedConditionIgnoresRolledBackDeployment(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	suffix := workflowTestSuffix()
	web, api := "web-"+suffix, "api-"+suffix
	useDeployAncestryForTest(t, &fakeDeployAncestry{contains: map[string]bool{web + "@sha-new": true, web + "@sha-redeploy": true, api + "@sha-api": true}})
	issue := deployTestIssue(t, "deployed rollback")
	mergedPRForDeployTest(t, issue, 1, web, 7)
	mergedPRForDeployTest(t, issue, 1, api, 7)
	wait := deployedWaitForTest(t, issue, agent)

	for _, step := range []struct{ repo, sha string }{{web, "sha-new"}, {web, "sha-rollback"}, {api, "sha-api"}} {
		if n := deployForTest(t, wait, step.repo, step.sha); n != 0 {
			t.Fatalf("woke %d times after %s@%s with web rolled back", n, step.repo, step.sha)
		}
	}
	if n := deployForTest(t, wait, web, "sha-redeploy"); n != 1 {
		t.Fatalf("woke %d times after web redeployed, want 1", n)
	}
}

// One deployment checks every pending pull request in bounded batches.
func TestDeployedConditionChecksBeyondOneBatch(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	repo := "mono-" + workflowTestSuffix()
	useDeployAncestryForTest(t, &fakeDeployAncestry{contains: map[string]bool{repo + "@sha-all": true}})
	issue := deployTestIssue(t, "deployed many")
	for n := int32(1); n <= 51; n++ {
		mergedPRForDeployTest(t, issue, 1, repo, n)
	}
	wait := deployedWaitForTest(t, issue, agent)
	if n := deployForTest(t, wait, repo, "sha-all"); n != 1 {
		t.Fatalf("woke %d times after one deployment of all 51 merges, want 1", n)
	}
}

// A failed check is retried on the next sweep; a negative answer is kept.
func TestDeployedConditionRetriesFailedChecks(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	suffix := workflowTestSuffix()
	live, stale := "live-"+suffix, "stale-"+suffix
	ancestry := &fakeDeployAncestry{contains: map[string]bool{live + "@" + deploySHAOld: true}, fail: true}
	useDeployAncestryForTest(t, ancestry)
	issue := deployTestIssue(t, "deployed outage")
	mergedPRForDeployTest(t, issue, 1, live, 7)
	wait := deployedWaitForTest(t, issue, agent)
	control := deployTestIssue(t, "deployed negative")
	mergedPRForDeployTest(t, control, 1, stale, 7)
	controlWait := deployedWaitForTest(t, control, agent)

	if n := deployForTest(t, wait, live, deploySHAOld); n != 0 {
		t.Fatalf("woke %d times while the compare was failing", n)
	}
	ancestry.fail = false
	if n := deployForTest(t, controlWait, stale, deploySHAOld); n != 0 {
		t.Fatalf("a deployment without the merge woke the control %d times", n)
	}
	tickWakeupForTest(t, wait)
	if n := len(wakeupRunsForTest(t, wait)); n != 1 {
		t.Fatalf("woke %d times after the compare recovered, want 1", n)
	}
	calls := ancestry.calls
	if err := testHandler.checkDeployments(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ancestry.calls != calls {
		t.Fatalf("a settled negative answer was checked again (%d calls)", ancestry.calls-calls)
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

func fireDeploymentStatusWebhook(t *testing.T, secret string, installationID int64, repo, sha, state, at string, statusID int64) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{
		"action":            "created",
		"deployment_status": map[string]any{"id": statusID, "state": state, "environment": "live", "created_at": at},
		"deployment":        map[string]any{"sha": sha},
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

func TestGitHubDeploymentStatusWebhookRecordsLatestSuccess(t *testing.T) {
	const secret = "deployment-status-secret"
	const installationID int64 = 31400314
	t.Setenv("GITHUB_WEBHOOK_SECRET", secret)
	repo := "svc-" + workflowTestSuffix()
	if _, err := testHandler.Queries.CreateGitHubInstallation(context.Background(), db.CreateGitHubInstallationParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: installationID, AccountLogin: "acme", AccountType: "Organization",
	}); err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, `DELETE FROM github_installation WHERE installation_id = $1`, installationID)
	dbfx.Cleanup(t, `DELETE FROM github_deployment_state WHERE workspace_id = $1 AND repo_name = $2`, testWorkspaceID, repo)
	liveSHA := func() string {
		var sha *string
		dbfx.QueryRow(t, `SELECT max(sha) FROM github_deployment_state WHERE workspace_id = $1 AND repo_name = $2 AND environment = 'live'`, testWorkspaceID, repo).Scan(&sha)
		if sha == nil {
			return ""
		}
		return *sha
	}
	fireDeploymentStatusWebhook(t, secret, installationID, repo, deploySHAOld, "failure", "2026-12-21T10:00:00Z", 1)
	if got := liveSHA(); got != "" {
		t.Fatalf("a failed deployment was recorded as %q", got)
	}
	fireDeploymentStatusWebhook(t, secret, installationID, repo, deploySHANew, "success", "2026-12-21T11:00:00Z", 3)
	// A late delivery of an earlier deployment does not replace a newer one.
	fireDeploymentStatusWebhook(t, secret, installationID, repo, deploySHAOld, "success", "2026-12-21T10:30:00Z", 2)
	if got := liveSHA(); got != deploySHANew {
		t.Fatalf("live sha = %q, want %s", got, deploySHANew)
	}
}

// GitHub timestamps have one-second resolution, so a deploy and its rollback
// can share created_at; the status id, which only grows, breaks the tie. A
// redelivery of the older status must never undo the rollback (RC-308 review).
func TestGitHubDeploymentStatusWebhookOrdersTiedTimestampsByStatusID(t *testing.T) {
	const secret = "deployment-status-secret"
	const installationID int64 = 31400315
	t.Setenv("GITHUB_WEBHOOK_SECRET", secret)
	if _, err := testHandler.Queries.CreateGitHubInstallation(context.Background(), db.CreateGitHubInstallationParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: installationID, AccountLogin: "acme", AccountType: "Organization",
	}); err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, `DELETE FROM github_installation WHERE installation_id = $1`, installationID)
	const at = "2026-12-21T10:00:00Z"
	for _, tc := range []struct {
		name  string
		order []int64 // status ids in arrival order; 41 deploys sha-41, 42 rolls back to sha-42
		want  string
	}{
		{"deploy then rollback then redelivered deploy", []int64{41, 42, 41}, fmt.Sprintf("%040x", 42)},
		{"rollback arrives first", []int64{42, 41}, fmt.Sprintf("%040x", 42)},
		{"duplicate rollback", []int64{41, 42, 42}, fmt.Sprintf("%040x", 42)},
		{"a later status at the same second wins", []int64{41, 42, 43}, fmt.Sprintf("%040x", 43)},
	} {
		repo := "tie-" + workflowTestSuffix()
		dbfx.Cleanup(t, `DELETE FROM github_deployment_state WHERE workspace_id = $1 AND repo_name = $2`, testWorkspaceID, repo)
		for _, id := range tc.order {
			fireDeploymentStatusWebhook(t, secret, installationID, repo, fmt.Sprintf("%040x", id), "success", at, id)
		}
		var got string
		dbfx.QueryRow(t, `SELECT sha FROM github_deployment_state WHERE workspace_id = $1 AND repo_name = $2 AND environment = 'live'`, testWorkspaceID, repo).Scan(&got)
		if got != tc.want {
			t.Errorf("%s: live sha = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// With the delivery gate on, a merged wait registered by a run on an earlier
// step starts its run on the step the merge entered, so that run can move the
// issue on (RC-308 review of PR 1). Gate off keeps the registering run's step.
func TestMergedWaitRunBindsToEnteredStepUnderDeliveryGate(t *testing.T) {
	seedTestCatalog(t)
	runtime := dbfx.Runtime(t, "merge wait")
	agent := dbfx.Agent(t, "merge wait agent", runtime)
	setWorkspacePRMergeStatusForTest(t, "in_review")
	plain := createWorkflowTestProject(t, "Merge bind "+workflowTestSuffix())
	setProjectWorkflow(t, plain, map[string]any{"workflow_id": createTestWorkflow(t, "Merge bind plain "+workflowTestSuffix(), "in_progress", "in_review").ID}).Want(http.StatusOK)

	for _, tc := range []struct {
		gate bool
		want string
	}{{false, "in_progress"}, {true, "in_review"}} {
		setDeliveryGateForTest(t, tc.gate)
		issue := dbfx.Issue(t, "merge bind", testutil.Cols{"project_id": plain, "status": "in_progress", "assignee_type": "agent", "assignee_id": agent})
		dbfx.Cleanup(t, "DELETE FROM issue_wakeup WHERE issue_id=$1", issue)
		dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", issue)
		earlier := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": runtime, "status": "completed", "workflow_step": "in_progress"})
		wait := mergedWaitForTest(t, issue, agent, parseUUID(earlier))

		mergeLinkedPRs(t, issue)
		tickWakeupForTest(t, wait)

		runs := wakeupRunsForTest(t, wait)
		if len(runs) != 1 || runs[0].WorkflowStep.String != tc.want {
			t.Fatalf("gate=%v: merged wait runs = %+v, want one on %s", tc.gate, runs, tc.want)
		}
		run, _, _, raw := claimAgentInstructionsForTest(t, runtime)
		if run != uuidToString(runs[0].ID) {
			t.Fatalf("gate=%v: claim got %q, want merged wait %s: %s", tc.gate, run, uuidToString(runs[0].ID), raw)
		}
		if got := taskWorkflowStep(t, run); got != tc.want {
			t.Fatalf("gate=%v: claimed step = %q, want %q", tc.gate, got, tc.want)
		}
		dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, run)
	}
}

const deploySHAOld, deploySHANew = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"

// recordDeploymentForTest posts a record for acme/repo and returns a reader of
// the repository's live commit.
func recordDeploymentForTest(t *testing.T, repo string) (map[string]any, func() string) {
	t.Helper()
	dbfx.Cleanup(t, `DELETE FROM github_deployment_state WHERE workspace_id = $1 AND repo_name = $2`, testWorkspaceID, repo)
	return map[string]any{"repository": "acme/" + repo, "sha": deploySHAOld}, func() string {
		var sha *string
		dbfx.QueryRow(t, `SELECT max(sha) FROM github_deployment_state WHERE workspace_id = $1 AND repo_name = $2 AND environment = 'live'`, testWorkspaceID, repo).Scan(&sha)
		if sha == nil {
			return ""
		}
		return *sha
	}
}

// Only a person, or a person's own token, who is a workspace owner or admin
// attests a deployment.
func TestRecordDeploymentRequiresHumanOwnerOrAdmin(t *testing.T) {
	body, live := recordDeploymentForTest(t, "trust-"+workflowTestSuffix())
	user := func(role string) string {
		id := dbfx.User(t, "Deploy "+role, "deploy-"+role+"-"+workflowTestSuffix()+"@multica.ai")
		dbfx.Member(t, testWorkspaceID, id, role)
		return id
	}
	post := func(userID, actorSource string) *http.Request {
		req := newRequestAs(userID, "POST", "/api/deployments/record", body)
		req.Header.Set("X-Actor-Source", actorSource)
		return req
	}
	for name, req := range map[string]*http.Request{
		"member": post(user("member"), ""), "agent run of the owner": post(testUserID, "task_token"), "mcp token of the owner": post(testUserID, "mcp"),
	} {
		testutil.Call(t, testHandler.RecordDeployment, req).Want(http.StatusForbidden)
		if live() != "" {
			t.Fatalf("%s: deployment was stored", name)
		}
	}
	for _, id := range []string{testUserID, user("admin")} {
		testutil.Call(t, testHandler.RecordDeployment, post(id, "")).Want(http.StatusOK)
	}
	if live() != deploySHAOld {
		t.Fatalf("live sha = %q, want %q", live(), deploySHAOld)
	}
}

// A record names a repository and a full commit id: a branch or short sha
// would change meaning between the record and the ancestry check.
func TestRecordDeploymentValidatesInput(t *testing.T) {
	for _, body := range []map[string]any{
		{"repository": "acme", "sha": deploySHAOld},
		{"repository": "acme/web/extra", "sha": deploySHAOld},
		{"repository": "acme/web", "sha": ""},
		{"repository": "acme/web", "sha": "main"},
		{"repository": "acme/web", "sha": deploySHAOld[:12]},
		{"repository": "acme/web", "sha": deploySHAOld + deploySHAOld[:24]},
		{"repository": "acme/web", "sha": deploySHAOld, "environment": "Live Prod!"},
	} {
		req := newRequest("POST", "/api/deployments/record", body)
		testutil.Call(t, testHandler.RecordDeployment, req).Want(http.StatusBadRequest)
	}
}

// A record means "this commit is deployed now": it records rollbacks, a later
// delivery of an earlier GitHub status does not undo it, and it is never
// reported as stored when a later deployment is already on file.
func TestRecordDeploymentOrdersAgainstOtherDeployments(t *testing.T) {
	body, live := recordDeploymentForTest(t, "order-"+workflowTestSuffix())
	repo := strings.TrimPrefix(body["repository"].(string), "acme/")
	record := func(sha string, want int) {
		t.Helper()
		body["sha"] = sha
		testutil.Call(t, testHandler.RecordDeployment, newRequest("POST", "/api/deployments/record", body)).Want(want)
	}
	webhook := func(sha string, at time.Time) {
		t.Helper()
		if err := testHandler.saveDeployment(context.Background(), parseUUID(testWorkspaceID), "acme", repo, "live", sha, at, 7); err != nil {
			t.Fatal(err)
		}
	}
	record(deploySHAOld, http.StatusOK)
	record(strings.ToUpper(deploySHANew), http.StatusOK)
	webhook("late-delivery", time.Now().Add(-time.Hour))
	if live() != deploySHANew {
		t.Fatalf("live sha = %q, want %q", live(), deploySHANew)
	}
	record(deploySHAOld, http.StatusOK) // rollback
	if live() != deploySHAOld {
		t.Fatalf("live sha after rollback = %q, want %q", live(), deploySHAOld)
	}
	webhook("from-a-later-clock", time.Now().Add(time.Hour))
	record(deploySHANew, http.StatusConflict)
	if live() != "from-a-later-clock" {
		t.Fatalf("live sha = %q, want the later deployment kept", live())
	}
}

func TestRecordedDeploymentWakesTheDeployedWait(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	repo := "manual-" + workflowTestSuffix()
	useDeployAncestryForTest(t, &fakeDeployAncestry{contains: map[string]bool{repo + "@" + deploySHAOld: true}})
	issue := deployTestIssue(t, "recorded deployment")
	mergedPRForDeployTest(t, issue, 1, repo, 9)
	wait := deployedWaitForTest(t, issue, agent)

	req := newRequest("POST", "/api/deployments/record", map[string]any{"repository": "Acme/" + repo, "sha": deploySHAOld})
	testutil.Call(t, testHandler.RecordDeployment, req).Want(http.StatusOK)
	if err := testHandler.checkDeployments(context.Background()); err != nil {
		t.Fatal(err)
	}
	tickWakeupForTest(t, wait)
	if n := len(wakeupRunsForTest(t, wait)); n != 1 {
		t.Fatalf("woke %d times after the record, want 1", n)
	}
}
