package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestIssueMoveWarnsAboutLinkedRepository(t *testing.T) {
	if testHandler == nil {
		t.Skip("database fixture required")
	}
	const installationID = 30264159
	const secret = "project-repo-move"
	t.Setenv("GITHUB_WEBHOOK_SECRET", secret)
	source := createTestProjectForResources(t, "Source")
	target := createTestProjectForResources(t, "Destination")
	createRepo := func(project, url string) {
		t.Helper()
		req := withURLParam(newRequest("POST", "/api/projects/"+project+"/resources", map[string]any{
			"resource_type": "github_repo",
			"resource_ref":  map[string]string{"url": url},
		}), "id", project)
		testutil.Call(t, testHandler.CreateProjectResource, req).Want(http.StatusCreated)
	}
	createRepo(target.ID, "https://github.com/acme/other")
	issue := prAutoCompleteTestIssue(t, "Repository move", installationID)
	move := func(id, project string, confirmed bool, credential middleware.CredentialType) *testutil.Response {
		t.Helper()
		req := withURLParam(newRequest("PATCH", "/api/issues/"+id, map[string]any{
			"project_id": project, "confirm_repository_loss": confirmed,
		}), "id", id)
		req = req.WithContext(middleware.WithPrincipal(req.Context(), middleware.Principal{
			CredentialType: credential, UserID: testUserID,
		}))
		return testutil.Call(t, testHandler.UpdateIssue, req)
	}
	move(issue.ID, source.ID, false, middleware.CredentialSessionCookie).Want(http.StatusOK)
	firePRWebhook(t, secret, installationID, 159, issue.Identifier+": change", "", "fix/change", "opened")
	if linkedPRCountForTest(t, issue.ID) != 1 {
		t.Fatal("expected one linked pull request")
	}

	warning := move(issue.ID, target.ID, false, middleware.CredentialSessionCookie).Want(http.StatusConflict)
	if !strings.Contains(warning.Body.String(), "acme/widget") {
		t.Fatalf("missing repository in warning: %s", warning.Body.String())
	}
	const hint = "multica project create --title 'widget' --repo 'https://github.com/acme/widget'"
	assertAgentDenial := func(wantHint bool) {
		t.Helper()
		denial := move(issue.ID, target.ID, true, middleware.CredentialTaskToken).Want(http.StatusForbidden)
		body := denial.Body.String()
		if !strings.Contains(body, "project_repository_access_required") || strings.Contains(body, hint) != wantHint {
			t.Fatalf("agent denial (want create hint %v): %s", wantHint, body)
		}
	}
	assertAgentDenial(false)
	setHandlerTestWorkspaceRepos(t, []map[string]string{{"url": "https://github.com/acme/widget"}})
	assertAgentDenial(true)
	createRepo(source.ID, "https://github.com/acme/widget.git")
	assertAgentDenial(false)
	move(issue.ID, source.ID, false, middleware.CredentialSessionCookie).Want(http.StatusOK)
	move(issue.ID, target.ID, true, middleware.CredentialSessionCookie).Want(http.StatusOK)

	control := prAutoCompleteTestIssue(t, "No linked repository", installationID)
	move(control.ID, source.ID, false, middleware.CredentialSessionCookie).Want(http.StatusOK)
	move(control.ID, target.ID, false, middleware.CredentialSessionCookie).Want(http.StatusOK)

	brief := prAutoCompleteTestIssue(t, "Repository in brief", installationID)
	move(brief.ID, source.ID, false, middleware.CredentialSessionCookie).Want(http.StatusOK)
	req := withURLParam(newRequest("PUT", "/api/issues/"+brief.ID, map[string]any{
		"description": "Use [the repository](https://github.com/acme/widget.git).",
	}), "id", brief.ID)
	testutil.Call(t, testHandler.UpdateIssue, req).Want(http.StatusOK)
	move(brief.ID, target.ID, false, middleware.CredentialSessionCookie).Want(http.StatusConflict)
}
