package handler

import (
	"net/http"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestProjectRepoScopeApprovalAppliesOnlyToDestination(t *testing.T) {
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "project-repo-test")
	enablePasskeys(t)
	owner, email := newTwoFactorUser(t)
	key, _ := enrollPasskey(t, owner, email)
	workspace := dbfx.Workspace(t, "Repository approval", "project-approval-"+uuid.NewString())
	f := testutil.New(testPool, workspace, owner)
	f.Member(t, workspace, owner, "owner")
	f.Exec(t, `UPDATE workspace SET repos='[{"url":"https://github.com/example/missing"}]' WHERE id=$1`, workspace)
	project := f.Project(t, "Destination")
	other := f.Project(t, "Other project")
	issue := f.Issue(t, "Lost repository access", testutil.Cols{"project_id": project, "status": "in_progress"})
	runtime := f.Runtime(t, "Repository approval runtime")
	agent := f.Agent(t, "Repository approval requester", runtime, testutil.Cols{"owner_id": owner})
	taskID := f.Task(t, agent, testutil.Cols{
		"status": "running", "runtime_id": runtime, "issue_id": issue,
		"originator_user_id": owner, "accountable_user_id": owner, "claimed_project_id": project,
		"issue_project_captured": true,
	})
	ctx := t.Context()
	task, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(taskID))
	if err != nil {
		t.Fatal(err)
	}
	ws, err := testHandler.Queries.GetWorkspace(ctx, parseUUID(workspace))
	if err != nil {
		t.Fatal(err)
	}
	note := func() {
		testHandler.noteProjectRepoScopeDenial(ctx, ws.ID, parseUUID(project), task, "example", "missing")
	}
	note()
	note()

	call := func(endpoint http.HandlerFunc, proposal string, body any) *testutil.Response {
		t.Helper()
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "project-repo-browser"}).SignedString(auth.JWTSecret())
		if err != nil {
			t.Fatal(err)
		}
		r := withURLParams(sessionRequest(owner, http.MethodPost, "/?issue_id="+issue, body), "id", workspace, "proposalId", proposal)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Workspace-ID", workspace)
		r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), middleware.Principal{
			CredentialType: middleware.CredentialSessionBearer, UserID: owner, Client: auth.SessionClientLogin,
		}))
		return testutil.Call(t, endpoint, r)
	}
	var locators []configApprovalLocator
	call(testHandler.ListConfigApprovals, "", nil).Want(http.StatusOK).JSON(&locators)
	if len(locators) != 1 {
		t.Fatalf("expected one approval card, got %+v", locators)
	}
	id := locators[0].ID
	preview := call(testHandler.GetConfigApproval, id, nil).Want(http.StatusOK).Map()
	if preview["target_name"] != "Destination" || preview["can_decide"] != true {
		t.Fatalf("wrong approval target: %v", preview)
	}
	resources := func(projectID string) []db.ProjectResource {
		t.Helper()
		rows, err := testHandler.Queries.ListProjectResourcesInWorkspace(ctx, db.ListProjectResourcesInWorkspaceParams{
			ProjectID: parseUUID(projectID), WorkspaceID: ws.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if len(resources(project)) != 0 {
		t.Fatal("scope refusal attached the repository before owner approval")
	}
	var ceremony passkeyCeremony
	call(testHandler.BeginConfigApproval, id, nil).Want(http.StatusOK).JSON(&ceremony)
	proof := map[string]any{"ceremony": ceremony.Ceremony, "credential": key.get(t, ceremony.Options)}
	f.Exec(t, `UPDATE issue SET project_id=$1 WHERE id=$2`, other, issue)
	call(testHandler.ApplyConfigApproval, id, proof).Want(http.StatusNotFound)
	f.Exec(t, `UPDATE issue SET project_id=$1 WHERE id=$2`, project, issue)
	call(testHandler.ApplyConfigApproval, id, proof).Want(http.StatusOK)
	call(testHandler.ApplyConfigApproval, id, proof).Want(http.StatusConflict)
	updated, err := testHandler.Queries.GetWorkspace(ctx, ws.ID)
	if err != nil || string(updated.Repos) != string(ws.Repos) {
		t.Fatalf("workspace registry changed: %s, %v", updated.Repos, err)
	}
	_, repos := projectResourcesForClaim(resources(project))
	if len(repos) != 1 || !managedRepoTokenAllows(repos, "example", "missing") || len(resources(other)) != 0 {
		t.Fatalf("approval attached the wrong repository or project: %+v", repos)
	}
}
