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
	t.Setenv("MULTICA_WORKSPACE_SETTINGS_REVIEW", "true")
	owner, _ := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	member, _ := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, member, "member")
	issue := dbfx.Issue(t, "Agent context proposal")
	dbfx.Cleanup(t, "DELETE FROM agent_config_proposal WHERE source_kind='issue' AND source_id=$1", issue)
	const body = `{"context":"New Agent context","reason":"Add context","request_key":"replay"}`
	pat := middleware.PATAuth{UserID: owner, TokenName: "Local agent"}
	oauth := middleware.PATAuth{UserID: owner, AuthType: "oauth", ClientName: "Local MCP", WorkspaceID: testWorkspaceID, Scopes: []string{auth.PATScopeMCPWrite}}
	file := func(t *testing.T, user, issue, channel, body string, token middleware.PATAuth, status int) *testutil.Response {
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
	file(t, owner, issue, "", body, middleware.PATAuth{}, http.StatusForbidden)
	readOnly := oauth
	readOnly.Scopes = []string{auth.PATScopeMCPRead}
	file(t, owner, issue, "mcp", body, readOnly, http.StatusForbidden)
	memberPAT := pat
	memberPAT.UserID = member
	file(t, member, issue, "", body, memberPAT, http.StatusForbidden)
	file(t, owner, issue, "", `{"context":"text","reason":"reason","settings":{}}`, pat, http.StatusBadRequest)
	other := dbfx.Workspace(t, "Other workspace", "other-context-proposal")
	otherIssue := dbfx.Issue(t, "Other issue", testutil.Cols{"workspace_id": other})
	file(t, owner, otherIssue, "", body, pat, http.StatusNotFound)
	wrongGrant := oauth
	wrongGrant.WorkspaceID = other
	file(t, owner, issue, "mcp", body, wrongGrant, http.StatusForbidden)

	created := file(t, owner, issue, "", body, pat, http.StatusCreated).Map()
	retry := file(t, owner, issue, "", body, pat, http.StatusOK).Map()
	id := created["id"].(string)
	if retry["id"] != id || !strings.Contains(created["url"].(string), "#config-approval-"+id) {
		t.Fatalf("unexpected filing or retry: %v / %v", created, retry)
	}
	file(t, owner, issue, "", strings.Replace(body, "New Agent context", "Different", 1), pat, http.StatusConflict)
	mcp := file(t, owner, issue, "mcp", strings.Replace(body, "replay", "oauth", 1), oauth, http.StatusCreated).Map()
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
	if public["changes"] != nil || public["reason"] != nil || public["another_pending"] != nil || public["waiting"] != nil {
		t.Fatal("non-owner received a proposal diff or an owner waiting state")
	}
	preview := testutil.Call(t, testHandler.GetConfigApproval, request(owner, http.MethodGet, "/")).Want(http.StatusOK).Map()
	if preview["can_decide"] != false || preview["can_decline"] != true || preview["waiting_for_review"] != true ||
		preview["reason"] != "Add context" || preview["another_pending"] != true {
		t.Fatalf("unexpected waiting card: %v", preview)
	}
	dbfx.Exec(t, "UPDATE agent_config_proposal SET status = 'applied' WHERE id = $1", created["id"])
	if latest := testutil.Call(t, testHandler.GetConfigApproval, request(owner, http.MethodGet, "/")).Want(http.StatusOK).Map(); latest["another_pending"] != false {
		t.Fatalf("an applied sibling should not count as pending: %v", latest)
	}
	id = created["id"].(string)
	if applied := testutil.Call(t, testHandler.GetConfigApproval, request(owner, http.MethodGet, "/")).Want(http.StatusOK).Map(); applied["another_pending"] != true {
		t.Fatalf("the applied card should disclose the pending sibling: %v", applied)
	}
	id = mcp["id"].(string)
	filing := preview["changes"].(map[string]any)["filing"].(map[string]any)
	if filing["channel"] != "MCP OAuth" || filing["name"] != "Local MCP" {
		t.Fatalf("unexpected attribution: %v", filing)
	}
	list := testutil.Call(t, testHandler.ListConfigApprovals, request(owner, http.MethodGet, "/?issue_id="+issue)).Want(http.StatusOK)
	if !strings.Contains(list.Body.String(), id) {
		t.Fatal("proposal is missing from its issue")
	}
	var requests int
	if err := testPool.QueryRow(t.Context(), `SELECT count(*) FROM inbox_item
		WHERE type = 'config_approval_requested' AND details->>'proposal_id' = $1`, id).Scan(&requests); err != nil || requests != 0 {
		t.Fatalf("proposal awaiting independent review appeared in the approval inbox: %d (%v)", requests, err)
	}
	testutil.Call(t, testHandler.DeclineWorkspaceConfigApproval, request(member, http.MethodPost, "/")).Want(http.StatusForbidden)
	testutil.Call(t, testHandler.DeclineWorkspaceConfigApproval, request(owner, http.MethodPost, "/")).Want(http.StatusOK)
	testutil.Call(t, testHandler.DeclineWorkspaceConfigApproval, request(owner, http.MethodPost, "/")).Want(http.StatusOK)
	testutil.Call(t, testHandler.GetConfigApprovalReceipt, request(owner, http.MethodGet, "/")).Want(http.StatusNotFound)
	for _, scenario := range []struct {
		name, expireSQL string
	}{
		{"declined", "UPDATE agent_config_proposal SET status = 'declined' WHERE id = $1"},
		{"expired", "UPDATE agent_config_proposal SET expires_at = now() - interval '1 second' WHERE id = $1"},
		{"stale", "UPDATE agent_config_proposal SET before_hash = 'old workspace revision' WHERE id = $1"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			payload := strings.Replace(body, "replay", scenario.name, 1)
			original := file(t, owner, issue, "", payload, pat, http.StatusCreated).Map()
			dbfx.Exec(t, scenario.expireSQL, original["id"])
			file(t, owner, issue, "", strings.Replace(payload, "New Agent context", "Different", 1), pat, http.StatusConflict)
			fresh := file(t, owner, issue, "", payload, pat, http.StatusCreated).Map()
			if fresh["id"] == original["id"] {
				t.Fatal("filing reused the old card link")
			}
			if replay := file(t, owner, issue, "", payload, pat, http.StatusOK).Map(); replay["id"] != fresh["id"] {
				t.Fatalf("retry returned a different card: %v", replay)
			}
			var oldCanApply bool
			if err := testPool.QueryRow(t.Context(), "SELECT status = 'pending' AND expires_at > now() FROM agent_config_proposal WHERE id = $1", original["id"]).Scan(&oldCanApply); err != nil || oldCanApply {
				t.Fatalf("old card was lost or still pending: %v (%v)", oldCanApply, err)
			}
		})
	}

	var unchanged bool
	if err := testPool.QueryRow(t.Context(), "SELECT context IS DISTINCT FROM 'New Agent context' FROM workspace WHERE id=$1", testWorkspaceID).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("filing or decline changed workspace context: %v (%v)", unchanged, err)
	}
}
