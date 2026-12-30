package handler

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestRuntimeOrderPasskeyApproval(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	enablePasskeys(t)
	enableAgentSecretsForTest(t, 0x32)
	owner, email := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	key, _ := enrollPasskey(t, owner, email)
	session, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "runtime-order-owner"}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"off", "log"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MULTICA_CONFIG_WRITE_MODE", mode)
			t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "runtime-order-test")
			f := newProposalFixture(t)
			dbfx.Cleanup(t, "DELETE FROM agent_runtime_pool_member WHERE agent_id = $1", f.targetID)
			dbfx.Cleanup(t, "DELETE FROM agent_runtime_move WHERE agent_id = $1", f.targetID)
			for i, id := range []string{f.codexRuntime, f.codexRuntime2} {
				dbfx.Exec(t, `INSERT INTO agent_runtime_pool_member (agent_id, runtime_id, workspace_id, position, authorized_by, custom_args)
					VALUES ($1,$2,$3,$4,$5,'["--token=runtime-fixture-arg"]')`, f.targetID, id, testWorkspaceID, i, testUserID)
			}
			ids := []string{f.codexRuntime2, f.codexRuntime}
			propose := func(order []string, requestKey string, status int) *testutil.Response {
				t.Helper()
				body, _ := json.Marshal(map[string]any{"operation": "agent.runtime-order.update.v1",
					"runtime_order": order, "reason": "Review fallback order", "request_key": requestKey})
				r := f.request(string(body))
				r = r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID}))
				return testutil.Call(t, testHandler.CreateAgentConfigProposal, r).Want(status)
			}
			storedOrder := func() []string {
				t.Helper()
				var values []string
				dbfx.QueryRow(t, `SELECT array_agg(runtime_id::text ORDER BY position) FROM agent_runtime_pool_member WHERE agent_id=$1`, f.targetID).Scan(&values)
				return values
			}
			propose([]string{f.claudeRuntime, f.codexRuntime}, "unlisted", http.StatusBadRequest)
			propose([]string{f.codexRuntime2}, "omits-current", http.StatusBadRequest)
			propose([]string{f.codexRuntime, f.codexRuntime}, "duplicate", http.StatusBadRequest)
			created, _ := proposalChanges(t, propose(ids, "desired", http.StatusCreated))
			stale, _ := proposalChanges(t, propose(ids, "stale", http.StatusCreated))
			if slices.Equal(storedOrder(), ids) || strings.Contains(string(created.Changes), "runtime-fixture-arg") {
				t.Fatal("proposal wrote the order or disclosed launch arguments")
			}
			call := func(endpoint http.HandlerFunc, method, id string, body any) *testutil.Response {
				t.Helper()
				r := withURLParams(sessionRequest(owner, method, "/", body), "id", testWorkspaceID, "proposalId", id)
				r.Header.Set("Authorization", "Bearer "+session)
				r.Header.Set("X-Workspace-ID", testWorkspaceID)
				r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()),
					middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: owner, Client: auth.SessionClientLogin}))
				return testutil.Call(t, endpoint, r)
			}
			proof := func(id string) map[string]any {
				t.Helper()
				var c passkeyCeremony
				call(testHandler.BeginConfigApproval, http.MethodPost, id, nil).Want(http.StatusOK).JSON(&c)
				return map[string]any{"ceremony": c.Ceremony, "credential": key.get(t, c.Options)}
			}
			originalProof, staleProof := proof(created.ID), proof(stale.ID)
			call(testHandler.ApplyConfigApproval, http.MethodPost, created.ID, originalProof).Want(http.StatusOK)
			if !slices.Equal(storedOrder(), ids) {
				t.Fatal("apply did not save the approved order")
			}
			call(testHandler.ApplyConfigApproval, http.MethodPost, stale.ID, staleProof).Want(http.StatusConflict)
			call(testHandler.ApplyConfigApproval, http.MethodPost, created.ID, originalProof).Want(http.StatusConflict)
			receipt := call(testHandler.GetConfigApprovalReceipt, http.MethodGet, created.ID, nil).Want(http.StatusOK)
			if receipt.Map()["applied_by"] != owner || strings.Contains(receipt.Body.String(), "runtime-fixture-arg") {
				t.Fatal("receipt did not record owner or disclosed launch arguments")
			}
			cleared, _ := proposalChanges(t, propose([]string{}, "remove-order", http.StatusCreated))
			call(testHandler.ApplyConfigApproval, http.MethodPost, cleared.ID, proof(cleared.ID)).Want(http.StatusOK)
			if len(storedOrder()) != 0 {
				t.Fatal("empty order did not remove the fallback entries")
			}
		})
	}
}
