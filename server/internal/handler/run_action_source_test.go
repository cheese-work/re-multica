package handler

import (
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

type stopRequestSource struct {
	credential middleware.CredentialType
	platform   string
}

var stopRequestSources = []stopRequestSource{
	{middleware.CredentialSessionCookie, "web"},
	{middleware.CredentialPAT, "cli"},
}

func (s stopRequestSource) request(t *testing.T, r *http.Request) *http.Request {
	t.Helper()
	r = r.WithContext(middleware.SetClientMetadata(r.Context(), s.platform, "", ""))
	if s.credential == middleware.CredentialPAT {
		return cancelWithPAT(r, newCancelTestPAT(t))
	}
	return r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{
		CredentialType: s.credential, UserID: testUserID,
	}))
}

func (s stopRequestSource) assertCancelled(t *testing.T, taskID string) {
	t.Helper()
	row, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(taskID))
	if err != nil {
		t.Fatal(err)
	}
	actor := taskCancellationActorToResponse(row)
	if actor == nil || actor.Type != "member" || actor.ID != testUserID ||
		actor.CredentialType != string(s.credential) || actor.ClientPlatform != s.platform {
		t.Fatalf("cancelled task %s source = %+v, want member %s via %s/%s", taskID, actor, testUserID, s.credential, s.platform)
	}
}

func TestCancelIssueStopRunsRequestSource(t *testing.T) {
	for i, source := range stopRequestSources {
		t.Run(string(source.credential), func(t *testing.T) {
			agent := createHandlerTestAgent(t, "Issue stop provenance", []byte("[]"))
			issueID := insertAgentAssignedIssue(t, agent, 92170+i, "issue-stop-provenance")
			taskID := insertIssueTaskWithStatus(t, agent, issueID, "running")
			req := withURLParam(newRequest(http.MethodPut, "/api/issues/"+issueID,
				map[string]any{"status": "cancelled", "cancel_runs": "stop"}), "id", issueID)
			testutil.Call(t, testHandler.UpdateIssue, source.request(t, req)).Want(http.StatusOK)
			source.assertCancelled(t, taskID)
		})
	}
}

func (s stopRequestSource) updateIssue(t *testing.T, issueID string, body map[string]any) *testutil.Response {
	t.Helper()
	req := withURLParam(newRequest(http.MethodPut, "/api/issues/"+issueID, body), "id", issueID)
	return testutil.Call(t, testHandler.UpdateIssue, s.request(t, req))
}
