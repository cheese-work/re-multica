package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestReleaseCandidateGuardsMerge(t *testing.T) {
	createTestCustomStatus(t, "merged", "started")
	setWorkspacePRMergeStatusForTest(t, "merged")
	setHandlerTestWorkspaceRepos(t, []map[string]string{{"url": "https://github.com/config-owner/policy"}})
	policyInstallation := linkGitHubInstallation(t, testWorkspaceID, "config-owner")
	pem, key := generateTestRSAKeyPEM(t)
	t.Setenv("GITHUB_APP_ID", "424242")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", string(pem))
	t.Setenv(ciguard.AppScopeOrgEnv, "acme")
	t.Setenv(appScopeSourceEnv, "repos/config-owner/policy/contents/guard.json?ref=main")

	const mergeSHA = "0123456789abcdef0123456789abcdef01234567"
	const appPath = "/repos/acme/xy001-app"
	var tagged, contains atomic.Bool
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case fmt.Sprintf("/app/installations/%d/access_tokens", policyInstallation):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"policy","permissions":{"contents":"read","metadata":"read"},"repositories":[{"name":"policy","owner":{"login":"config-owner"}}]}`)
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"app","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/installation/token":
			w.WriteHeader(http.StatusNoContent)
		case "/repos/config-owner/policy/contents/guard.json":
			fmt.Fprint(w, `{"version":1,"repository_allowlist":{"acme":["XY001-app"]}}`)
		case appPath + "/actions/workflows/ci.yml/runs":
			fmt.Fprint(w, `{"workflow_runs":[{"name":"CI main"},{"name":"CI 1.2.2-rc04","run_started_at":"2026-01-01T09:00:00Z","updated_at":"2026-01-01T09:09:00Z"}]}`)
		case appPath + "/pulls/17":
			fmt.Fprintf(w, `{"merged":true,"merged_at":%q,"merge_commit_sha":%q,"changed_files":1,"base":{"ref":"release/1.2.3"}}`, time.Now().Add(-2*time.Hour).Format(time.RFC3339), mergeSHA)
		case appPath + "/pulls/17/files":
			fmt.Fprint(w, `[{"filename":"app/src/main/java/Example.kt"}]`)
		case appPath + "/git/matching-refs/tags/1.2.3-rc":
			if tagged.Load() {
				fmt.Fprint(w, `[{"ref":"refs/tags/1.2.3-rc01"}]`)
			} else {
				fmt.Fprint(w, `[]`)
			}
		case appPath + "/compare/" + mergeSHA + "...refs/tags/1.2.3-rc01":
			if contains.Load() {
				fmt.Fprint(w, `{"status":"ahead"}`)
			} else {
				fmt.Fprint(w, `{"status":"behind"}`)
			}
		case appPath + "/compare/refs/tags/1.2.3-rc01...release/1.2.3":
			if contains.Load() {
				fmt.Fprint(w, `{"ahead_by":0,"commits":[]}`)
			} else {
				fmt.Fprintf(w, `{"ahead_by":1,"commits":[{"sha":%q}]}`, mergeSHA)
			}
		case appPath + "/pulls":
			fmt.Fprintf(w, `[{"number":17,"state":"closed","merged_at":"2026-01-01T00:00:00Z","merge_commit_sha":%q},{"number":18,"state":"open","assignees":[{"login":"holder"}]}]`, mergeSHA)
		default:
			t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	previousBase, previousRefresh := githubAPIBase, testHandler.PRRefresh
	githubAPIBase = github.URL
	testHandler.PRRefresh = testHandler.newPRRefresh(ghsnapshot.NewClient("424242", key, github.URL, github.Client()))
	t.Cleanup(func() { githubAPIBase, testHandler.PRRefresh = previousBase, previousRefresh })

	issue := dbfx.Issue(t, "Release candidate required", testutil.Cols{"status": "in_progress"})
	pr := mergedPRForDeployTest(t, issue, 1, "xy001-app", 17)
	dbfx.Cleanup(t, "DELETE FROM comment WHERE issue_id=$1", issue)
	replay := func(want string) {
		t.Helper()
		testHandler.completeIssuesForSnapshotMerge(t.Context(), pr)
		status, _, _ := issueStatusAndAssignee(t, issue)
		if status != want {
			t.Fatalf("status = %s, want %s", status, want)
		}
	}
	replay("in_progress")
	move := map[string]any{"status": "merged"}
	wantGateRefusal(t, updateIssueForTest(t, issue, move), "release_candidate_required")
	replay("in_progress")
	var count int
	var report string
	dbfx.QueryRow(t, `SELECT count(*), COALESCE(max(content), '') FROM comment WHERE issue_id=$1 AND author_type='system'`, issue).Scan(&count, &report)
	if count != 1 || !strings.Contains(report, "RC owed") || !strings.Contains(report, "#17") || !strings.Contains(report, "#18") || !strings.Contains(report, "holder") {
		t.Fatalf("expected one RC debt report with merged and open work, got %d %q", count, report)
	}
	for _, want := range []string{"ETA", "9m0s", "RC holder", "release owner", "Blocked", "no RC tag contains"} {
		if !strings.Contains(report, want) {
			t.Errorf("missing %q in %q", want, report)
		}
	}
	tagged.Store(true)
	replay("in_progress")
	contains.Store(true)
	replay("merged")

	otherIssue := dbfx.Issue(t, "Outside the exact app allowlist", testutil.Cols{"status": "in_progress"})
	otherPR := mergedPRForDeployTest(t, otherIssue, 1, "xy001-other", 17)
	testHandler.completeIssuesForSnapshotMerge(t.Context(), otherPR)
	if status := issueStatusForTest(t, otherIssue); status != "merged" {
		t.Fatalf("out-of-scope status = %s, want merged", status)
	}
}

func TestReleaseCandidateETAUnavailable(t *testing.T) {
	for _, err := range []error{nil, fmt.Errorf("Actions unavailable")} {
		got := releaseCandidateETA(func(string, any) error { return err })
		if !strings.Contains(got, "unknown") {
			t.Fatalf("ETA without usable history = %q", got)
		}
	}
}
