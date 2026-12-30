package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestMilestoneLinkedBases(t *testing.T) {
	bases := []string{"release/1.3.0", "main", "release/1.3.0"}
	if got := milestoneNames("sa004-vpn", bases); !slices.Equal(got, []string{"SA004 1.3.0"}) {
		t.Fatal(got)
	}
	bases[0] = "release/1.4.0"
	if got := milestoneNames("sa004-vpn", bases); !slices.Equal(got, []string{"SA004 1.3.0", "SA004 1.4.0"}) {
		t.Fatal(got)
	}
	bases[2] = "main"
	if got := milestoneNames("sa004-vpn", bases); !slices.Equal(got, []string{"SA004 1.4.0"}) {
		t.Fatal(got)
	}
}
func TestMilestoneStart(t *testing.T) {
	names := []string{"SA004 1.3.0", "SA004 1.4.0"}
	err := requireMilestone(nil, names, "in_progress")
	if err == nil || !strings.Contains(err.Error(), "SA004 1.3.0") || !strings.Contains(err.Error(), "SA004 1.4.0") {
		t.Fatal(err)
	}
	for _, v := range []string{"No release", names[0]} {
		if err := requireMilestone([]string{v}, names, "in_progress"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMilestoneWorkflow(t *testing.T) {
	setHandlerTestWorkspaceRepos(t, []map[string]string{{"url": "https://github.com/config-owner/policy"}})
	policyInstallation := linkGitHubInstallation(t, testWorkspaceID, "config-owner")
	pem, key := generateTestRSAKeyPEM(t)
	t.Setenv("GITHUB_APP_ID", "424242")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", string(pem))
	t.Setenv(ciguard.AppScopeOrgEnv, "acme")
	t.Setenv(appScopeSourceEnv, "repos/config-owner/policy/contents/guard.json?ref=main")

	app := linkGitHubInstallation(t, testWorkspaceID, "acme")
	var offline atomic.Bool
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case fmt.Sprintf("/app/installations/%d/access_tokens", policyInstallation):
			w.WriteHeader(201)
			fmt.Fprint(w, `{"token":"policy","permissions":{"contents":"read","metadata":"read"},"repositories":[{"name":"policy","owner":{"login":"config-owner"}}]}`)
		case fmt.Sprintf("/app/installations/%d/access_tokens", app):
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"token":"app","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/installation/token":
			w.WriteHeader(204)
		case "/repos/config-owner/policy/contents/guard.json":
			fmt.Fprint(w, `{"version":1,"repository_allowlist":{"acme":["sa004-vpn"]}}`)
		case "/repos/acme/sa004-vpn/git/matching-refs/heads/release/":
			if offline.Load() {
				http.Error(w, "unavailable", 503)
				return
			}
			fmt.Fprint(w, `[{"ref":"refs/heads/release/1.3.0"},{"ref":"refs/heads/release/1.4.0"}]`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer github.Close()
	previousBase, previousRefresh := githubAPIBase, testHandler.PRRefresh
	githubAPIBase = github.URL
	testHandler.PRRefresh = testHandler.newPRRefresh(ghsnapshot.NewClient("424242", key, github.URL, github.Client()))
	t.Cleanup(func() { githubAPIBase, testHandler.PRRefresh = previousBase, previousRefresh })

	project := dbfx.Project(t, "sa004-vpn")
	issue := dbfx.Issue(t, "milestone", testutil.Cols{"project_id": project, "status": "todo"})
	dbfx.Cleanup(t, "DELETE FROM issue_property WHERE workspace_id=$1 AND name='Milestone'", testWorkspaceID)
	move := map[string]any{"status": "in_progress"}
	res := updateIssueForTest(t, issue, move)
	if !strings.Contains(res.Body.String(), "SA004 1.3.0, SA004 1.4.0, No release") {
		t.Fatal(res.Body.String())
	}
	wantGateRefusal(t, res, "milestone_required")
	agent := dbfx.Agent(t, "milestone worker", dbfx.Runtime(t, "milestone runtime"))
	queued := dbfx.Issue(t, "queued", testutil.Cols{"project_id": project, "status": "backlog", "assignee_type": "agent", "assignee_id": agent})
	refused := updateIssueForTest(t, queued, map[string]any{"status": "todo"})
	wantGateRefusal(t, refused, "milestone_required")
	if !strings.Contains(refused.Body.String(), `"target_status":"todo"`) || !strings.Contains(refused.Body.String(), "SA004 1.3.0, SA004 1.4.0, No release") {
		t.Fatal(refused.Body.String())
	}
	wantGateRefusal(t, updateIssueForTest(t, issue, map[string]any{"assignee_type": "agent", "assignee_id": agent}), "milestone_required")
	var first string
	pr := mergedPRForDeployTest(t, issue, app, "sa004-vpn", 17)
	set := func(name string) {
		dbfx.Exec(t, `UPDATE issue SET properties=jsonb_build_object(d.id::text,jsonb_build_array(o->>'id')) FROM issue_property d CROSS JOIN jsonb_array_elements(d.config->'options') o WHERE issue.id=$1 AND d.workspace_id=issue.workspace_id AND d.name='Milestone' AND o->>'name'=$2`, issue, name)
	}
	syncBase := func(base, state string) {
		dbfx.Exec(t, "UPDATE github_pull_request SET base_ref=$2,state=$3 WHERE id=$1", pr, base, state)
		if err := testHandler.ApplyMilestone(t.Context(), parseUUID(issue)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		var got string
		dbfx.QueryRow(t, `SELECT coalesce((SELECT o->>'name' FROM issue i JOIN issue_property d ON d.workspace_id=i.workspace_id CROSS JOIN jsonb_array_elements(d.config->'options') o WHERE i.id=$1 AND d.name='Milestone' AND i.properties->d.id::text->>0=o->>'id'),'')`, issue).Scan(&got)
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
	start := func(want int) {
		dbfx.Exec(t, "UPDATE issue SET status='todo' WHERE id=$1", issue)
		r := updateIssueForTest(t, issue, move)
		if r.Code != want || want == 422 && !strings.Contains(r.Body.String(), "restore the original Milestone") {
			t.Errorf("start %d want %d: %.180s", r.Code, want, r.Body.String())
		}
	}
	// Preserve manual values before the first release PR.
	for _, base := range []string{"", "main"} {
		set("SA004 1.3.0")
		syncBase(base, "open")
		check("SA004 1.3.0")
		start(200)
	}
	syncBase("release/1.4.0", "closed")
	check("SA004 1.3.0")
	// Description edits, archiving, and offline branch lookup.
	set("No release")
	dbfx.Exec(t, "UPDATE issue_property SET description='Edited' WHERE workspace_id=$1 AND name='Milestone'", testWorkspaceID)
	start(200)
	dbfx.Exec(t, "UPDATE issue_property SET archived_at=now() WHERE workspace_id=$1 AND name='Milestone'", testWorkspaceID)
	start(422)
	dbfx.Exec(t, "UPDATE issue_property SET archived_at=NULL,description='Release versions from linked pull requests' WHERE workspace_id=$1 AND name='Milestone'", testWorkspaceID)
	offline.Store(true)
	start(200)
	offline.Store(false)
	dbfx.Exec(t, "UPDATE github_pull_request SET state='merged' WHERE id=$1", pr)
	var p ghPullRequestPayload
	p.Repository.Owner.Login = "acme"
	p.Repository.Name = "sa004-vpn"
	p.PullRequest.Number = 17
	p.PullRequest.Merged = true
	p.PullRequest.State = "closed"
	p.PullRequest.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	p.Action = "edited"
	for i, v := range []string{"1.3.0", "1.4.0"} {
		p.PullRequest.UpdatedAt = time.Now().Add(time.Duration(i+1) * time.Hour).UTC().Format(time.RFC3339)
		p.PullRequest.Base.Ref = "release/" + v
		testHandler.mirrorPullRequestForWorkspace(t.Context(), parseUUID(testWorkspaceID), app, &p, prLinkPolicy{})
		var name, id, option string
		dbfx.QueryRow(t, `SELECT o->>'name',d.id::text,o->>'id' FROM issue i JOIN issue_property d ON d.workspace_id=i.workspace_id CROSS JOIN jsonb_array_elements(d.config->'options') o WHERE i.id=$1 AND d.name='Milestone' AND i.properties->d.id::text->>0=o->>'id'`, issue).Scan(&name, &id, &option)
		matches := func(value string) bool {
			return len(issueTableFixtureRows(t, map[string]struct{}{issue: {}}, issueTableFiltersRequest{Properties: map[string][]json.RawMessage{id: rawValues(value)}})) == 1
		}
		if !matches(option) || i > 0 && matches(first) {
			t.Fatal("filter did not follow PR base")
		}
		first = option
		if name != "SA004 "+v {
			t.Fatalf("pr %v: got %q", pr, name)
		}
		w := httptest.NewRecorder()
		testHandler.ListIssueTableGroups(w, newRequest(http.MethodPost, "/api/issues/table/groups", issueTableGroupsRequest{Query: statusCategoryQuery(project), Group: issueTableGroupSpec{Kind: "property", PropertyID: id, IncludeEmpty: true}, Page: issueTablePageRequest{Limit: 100}}))
		var groups issueTableGroupsResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &groups) != nil || len(groups.Groups) != 4 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	updateIssueForTest(t, issue, move)
	if status, _, _ := issueStatusAndAssignee(t, issue); status != "in_progress" {
		t.Fatal(status)
	}

	syncBase("release/1.2.0", "merged")
	check("SA004 1.2.0")
	start(200)
	syncBase("", "merged")
	check("SA004 1.2.0")
	syncBase("main", "merged")
	check("")
	syncBase("release/1.3.0", "open")
	set("SA004 1.4.0")
	syncBase("main", "open")
	check("SA004 1.4.0")
}
