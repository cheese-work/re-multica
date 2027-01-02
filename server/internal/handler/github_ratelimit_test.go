package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestGitHubRateLimitWorkspaceScope(t *testing.T) {
	t.Setenv("GITHUB_API_HEADROOM_FLOOR", "600")
	f := newAgentReviewFixture(t, "codex")
	f.recordPass(t, reviewHeadH, reviewBaseB)
	other := dbfx.Workspace(t, "Other quota workspace", "quota-other-"+uuid.NewString()[:8])
	otherInstall := f.installationID + 1_000_000
	if _, err := testHandler.Queries.CreateGitHubInstallation(t.Context(), db.CreateGitHubInstallationParams{
		WorkspaceID: parseUUID(other), InstallationID: otherInstall, AccountLogin: "other-install", AccountType: "Organization",
	}); err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, "DELETE FROM github_installation WHERE installation_id = $1", otherInstall)
	client := testHandler.PRRefresh.Client()
	var pr map[string]any
	if err := client.GetFreshJSON(t.Context(), otherInstall, fmt.Sprintf("/repos/acme/%s/pulls/7", f.repo), &pr); err != nil {
		t.Fatal(err)
	}

	request := func(workspace string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/github/rate-limit", nil)
		req.Header.Set("X-User-ID", testUserID)
		req.Header.Set("X-Workspace-ID", workspace)
		return req
	}
	before := f.gh.calls.Load()
	testutil.Call(t, testHandler.GetGitHubRateLimit, request(other)).Want(http.StatusNotFound)
	if got := f.gh.calls.Load(); got != before {
		t.Fatalf("unpermitted workspace made %d GitHub calls", got-before)
	}

	resp := testutil.Call(t, testHandler.GetGitHubRateLimit, request(testWorkspaceID)).Want(http.StatusOK)
	var result struct {
		Configured    bool
		Installations []githubQuotaInstallation
		Callers       []ghsnapshot.CallerStat
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if !result.Configured || len(result.Installations) != 1 {
		t.Fatalf("installations = %+v, configured = %v", result.Installations, result.Configured)
	}
	row := result.Installations[0]
	if row.AccountLogin != "acme-"+strings.TrimPrefix(f.repo, "agent-review-") || row.Quota == nil ||
		row.Quota.Remaining != 550 || row.Quota.Limit != 6000 || !row.Quota.Throttled || row.Quota.ObservedAt.IsZero() {
		t.Fatalf("unexpected installation row: %+v, quota: %+v", row, row.Quota)
	}
	// Recording the PASS reads the live base branch before evaluating the PR.
	if len(result.Callers) != 2 || result.Callers[0].Class != "GET pulls" || result.Callers[0].Network != 5 ||
		result.Callers[1].Class != "POST statuses" || result.Callers[1].Network != 1 {
		t.Fatalf("callers = %+v, want five PR reads and one status write from this workspace", result.Callers)
	}
	testutil.Call(t, testHandler.GetGitHubRateLimit, request(testWorkspaceID)).Want(http.StatusOK)
	if got := f.gh.calls.Load() - before; got != 1 {
		t.Fatalf("GitHub probes = %d, want 1", got)
	}
}
