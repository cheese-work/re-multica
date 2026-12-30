package handler

import (
	"net/http"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestAgentCapPasskeyApproval(t *testing.T) {
	enablePasskeys(t)
	owner, email := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	key, _ := enrollPasskey(t, owner, email)
	for _, mode := range []string{"off", "log"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MULTICA_CONFIG_WRITE_MODE", mode)
			t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "cap-approval-test")
			f := newProposalFixture(t)
			capOfAgent := func() int32 {
				t.Helper()
				var cap int32
				if err := testPool.QueryRow(t.Context(), `SELECT max_concurrent_tasks FROM agent WHERE id = $1`, f.targetID).Scan(&cap); err != nil {
					t.Fatal(err)
				}
				return cap
			}
			before := capOfAgent()
			propose := func(body string, status int) *testutil.Response {
				t.Helper()
				r := f.request(body)
				r = r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID}))
				return testutil.Call(t, testHandler.CreateAgentConfigProposal, r).Want(status)
			}
			const input = `{"operation":"agent.task-cap.update.v1","max_concurrent_tasks":7,"reason":"More room for parallel work"}`
			created, changes := proposalChanges(t, propose(input, http.StatusCreated))
			if changes["before"] != float64(before) || changes["max_concurrent_tasks"] != float64(7) || capOfAgent() != before {
				t.Fatalf("bad unexecuted proposal: %+v", changes)
			}
			token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "cap-owner-test"}).SignedString(auth.JWTSecret())
			if err != nil {
				t.Fatal(err)
			}
			call := func(endpoint http.HandlerFunc, method, id string, body any) *testutil.Response {
				t.Helper()
				r := withURLParams(sessionRequest(owner, method, "/", body), "id", testWorkspaceID, "proposalId", id)
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("X-Workspace-ID", testWorkspaceID)
				principal := middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: owner, Client: auth.SessionClientLogin}
				r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), principal))
				return testutil.Call(t, endpoint, r)
			}
			legacy, _ := proposalChanges(t, f.propose(t, `{"thinking_level":"medium","reason":"Legacy preview"}`, http.StatusCreated))
			call(testHandler.BeginConfigApproval, http.MethodPost, legacy.ID, nil).Want(http.StatusNotFound)
			var ceremony passkeyCeremony
			call(testHandler.BeginConfigApproval, http.MethodPost, created.ID, nil).Want(http.StatusOK).JSON(&ceremony)
			proof := map[string]any{"ceremony": ceremony.Ceremony, "credential": key.get(t, ceremony.Options)}
			other := propose(`{"operation":"agent.task-cap.update.v1","max_concurrent_tasks":8,"reason":"Different cap"}`, http.StatusCreated).Map()["id"].(string)
			call(testHandler.ApplyConfigApproval, http.MethodPost, other, proof).Want(http.StatusForbidden)
			if capOfAgent() != before {
				t.Fatal("a challenge for another proposal changed the cap")
			}
			call(testHandler.ApplyConfigApproval, http.MethodPost, created.ID, proof).Want(http.StatusOK)
			if capOfAgent() != 7 {
				t.Fatal("valid approval did not apply the stored cap")
			}
			call(testHandler.ApplyConfigApproval, http.MethodPost, created.ID, proof).Want(http.StatusConflict)
			call(testHandler.BeginConfigApproval, http.MethodPost, other, nil).Want(http.StatusConflict)
			call(testHandler.ApplyConfigApproval, http.MethodPost, other, proof).Want(http.StatusConflict)
			call(testHandler.GetConfigApprovalReceipt, http.MethodGet, created.ID, nil).Want(http.StatusOK)
			t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "")
			got := call(testHandler.GetConfigApprovalReceipt, http.MethodGet, created.ID, nil).Want(http.StatusOK).Map()
			if got["status"] != "applied" || got["target_agent_id"] != f.targetID {
				t.Fatalf("bad receipt: %+v", got)
			}
		})
	}
}
