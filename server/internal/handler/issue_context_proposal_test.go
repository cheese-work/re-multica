package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestIssueContextProposalOwnerToken(t *testing.T) {
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "issue-context-test")
	owner, _ := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	member, _ := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, member, "member")
	issue := dbfx.Issue(t, "Agent context proposal")
	dbfx.Cleanup(t, "DELETE FROM agent_config_proposal WHERE source_kind='issue' AND source_id=$1", issue)
	const body = `{"context":"New Agent context","reason":"Add context","request_key":"replay"}`
	pat := middleware.PATAuth{UserID: owner, TokenName: "Local agent"}
	oauth := middleware.PATAuth{UserID: owner, AuthType: "oauth", ClientName: "Local MCP", WorkspaceID: testWorkspaceID, Scopes: []string{auth.PATScopeMCPWrite}}
	file := func(user, issue, channel, body string, token middleware.PATAuth, status int) *testutil.Response {
		t.Helper()
		r := withURLParams(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), "id", testWorkspaceID, "issueRef", issue)
		r.Header.Set("X-User-ID", user)
		r.Header.Set("X-Workspace-ID", testWorkspaceID)
		r.Header.Set("X-Actor-Source", channel)
		if token.UserID != "" {
			kind := middleware.CredentialPAT
			if token.AuthType == "oauth" {
				kind = middleware.CredentialMCPOAuth
			}
			ctx := middleware.WithPersonalAccessToken(r.Context(), token)
			r = r.WithContext(middleware.WithPrincipal(ctx, middleware.Principal{CredentialType: kind, UserID: token.UserID}))
		} else {
			r = r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: user}))
		}
		return testutil.Call(t, testHandler.CreateIssueContextProposal, r).Want(status)
	}
	file(owner, issue, "", body, middleware.PATAuth{}, http.StatusForbidden)
	readOnly := oauth
	readOnly.Scopes = []string{auth.PATScopeMCPRead}
	file(owner, issue, "mcp", body, readOnly, http.StatusForbidden)
	memberPAT := pat
	memberPAT.UserID = member
	file(member, issue, "", body, memberPAT, http.StatusForbidden)
	file(owner, issue, "", `{"context":"text","reason":"reason","settings":{}}`, pat, http.StatusBadRequest)
	other := dbfx.Workspace(t, "Other workspace", "other-context-proposal")
	otherIssue := dbfx.Issue(t, "Other issue", testutil.Cols{"workspace_id": other})
	file(owner, otherIssue, "", body, pat, http.StatusNotFound)
	wrongGrant := oauth
	wrongGrant.WorkspaceID = other
	file(owner, issue, "mcp", body, wrongGrant, http.StatusForbidden)

	created := file(owner, issue, "", body, pat, http.StatusCreated).Map()
	retry := file(owner, issue, "", body, pat, http.StatusOK).Map()
	id := created["id"].(string)
	if retry["id"] != id || !strings.Contains(created["url"].(string), "#config-approval-"+id) {
		t.Fatalf("unexpected filing or retry: %v / %v", created, retry)
	}
	file(owner, issue, "", strings.Replace(body, "New Agent context", "Different", 1), pat, http.StatusConflict)
	mcp := file(owner, issue, "mcp", strings.Replace(body, "replay", "oauth", 1), oauth, http.StatusCreated).Map()
	id = mcp["id"].(string)
	request := func(user, method, path string) *http.Request {
		t.Helper()
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "context-proposal-session"}).SignedString(auth.JWTSecret())
		if err != nil {
			t.Fatal(err)
		}
		r := withURLParams(sessionRequest(user, method, path, nil), "id", testWorkspaceID, "proposalId", id)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Workspace-ID", testWorkspaceID)
		return r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()),
			middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: user, Client: auth.SessionClientLogin}))
	}
	public := testutil.Call(t, testHandler.GetConfigApproval, request(member, http.MethodGet, "/")).Want(http.StatusOK).Map()
	if _, exists := public["changes"]; exists {
		t.Fatal("non-owner received a proposal diff")
	}
	preview := testutil.Call(t, testHandler.GetConfigApproval, request(owner, http.MethodGet, "/")).Want(http.StatusOK).Map()
	if preview["can_decide"] != false || preview["can_decline"] != true || preview["waiting_for_review"] != true {
		t.Fatalf("unexpected waiting card: %v", preview)
	}
	filing := preview["changes"].(map[string]any)["filing"].(map[string]any)
	if filing["channel"] != "MCP OAuth" || filing["name"] != "Local MCP" {
		t.Fatalf("unexpected attribution: %v", filing)
	}
	list := testutil.Call(t, testHandler.ListConfigApprovals, request(owner, http.MethodGet, "/?issue_id="+issue)).Want(http.StatusOK)
	if !strings.Contains(list.Body.String(), id) {
		t.Fatal("proposal is missing from its issue")
	}
	testutil.Call(t, testHandler.DeclineWorkspaceConfigApproval, request(member, http.MethodPost, "/")).Want(http.StatusForbidden)
	testutil.Call(t, testHandler.DeclineWorkspaceConfigApproval, request(owner, http.MethodPost, "/")).Want(http.StatusOK)
	testutil.Call(t, testHandler.DeclineWorkspaceConfigApproval, request(owner, http.MethodPost, "/")).Want(http.StatusOK)
	testutil.Call(t, testHandler.GetConfigApprovalReceipt, request(owner, http.MethodGet, "/")).Want(http.StatusNotFound)
	var unchanged bool
	if err := testPool.QueryRow(t.Context(), "SELECT context IS DISTINCT FROM 'New Agent context' FROM workspace WHERE id=$1", testWorkspaceID).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("filing or decline changed workspace context: %v (%v)", unchanged, err)
	}
}
