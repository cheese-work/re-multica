package handler

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/multica-ai/multica/server/internal/agentsecret"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestRuntimeOrderPasskeyApproval(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	enablePasskeys(t)
	codec := enableAgentSecretsForTest(t, 0x32)
	owner, email := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	key, _ := enrollPasskey(t, owner, email)
	session, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "runtime-order-owner"}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"off", "log", "enforce"} {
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
			const approvedArgs = `["--search"]`
			if mode == "enforce" {
				sealed, err := codec.Seal(agentsecret.FieldAgentCustomArgs, parseUUID(testWorkspaceID), []byte(approvedArgs))
				if err != nil {
					t.Fatal(err)
				}
				dbfx.Exec(t, `UPDATE agent SET thinking_level = NULL, service_tier = NULL, custom_args = '[]',
					custom_args_sealed = $2 WHERE id = $1`, f.targetID, sealed)
				dbfx.Exec(t, `UPDATE agent_runtime_pool_member p
					SET model = a.model, custom_args = a.custom_args, custom_args_sealed = a.custom_args_sealed
					FROM agent a WHERE a.id = $1 AND p.agent_id = a.id AND p.runtime_id = a.runtime_id`, f.targetID)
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
				dbfx.QueryRow(t, `SELECT array_agg(runtime_id::text ORDER BY position) FROM agent_runtime_pool_member
                    WHERE agent_id=$1 AND (position IS NOT NULL OR authorized_by IS NOT NULL OR approval_id IS NOT NULL)`, f.targetID).Scan(&values)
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
			if mode == "enforce" {
				r := f.request(`{"operation":"agent.model-args.update.v1","model":"gpt-5.4","reason":"Review the model settings"}`)
				r = r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID}))
				model, _ := proposalChanges(t, testutil.Call(t, testHandler.CreateAgentConfigProposal, r).Want(http.StatusCreated))
				call(testHandler.ApplyConfigApproval, http.MethodPost, model.ID, proof(model.ID)).Want(http.StatusOK)

				var workspaceSettings []byte
				dbfx.QueryRow(t, `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&workspaceSettings)
				dbfx.Cleanup(t, `UPDATE workspace SET settings = $2 WHERE id = $1`, testWorkspaceID, workspaceSettings)
				dbfx.Exec(t, `UPDATE workspace SET settings = COALESCE(settings, '{}') || '{"runtime_fallback_enabled":true}' WHERE id = $1`, testWorkspaceID)
				dbfx.Exec(t, `UPDATE agent_runtime SET status = 'offline' WHERE id = $1`, f.codexRuntime)
				setArgs := func(args string) {
					t.Helper()
					sealed, err := codec.Seal(agentsecret.FieldAgentCustomArgs, parseUUID(testWorkspaceID), []byte(args))
					if err != nil {
						t.Fatal(err)
					}
					dbfx.Exec(t, `UPDATE agent SET custom_args_sealed = $2 WHERE id = $1`, f.targetID, sealed)
				}
				checkRuntime := func(want string) {
					t.Helper()
					if _, _, err := testHandler.TaskService.RunRuntimeFallback(t.Context()); err != nil {
						t.Fatal(err)
					}
					var got string
					dbfx.QueryRow(t, `SELECT runtime_id FROM agent WHERE id = $1`, f.targetID).Scan(&got)
					if got != want {
						t.Fatalf("runtime = %s, want %s", got, want)
					}
				}
				setArgs(`["--unapproved"]`)
				checkRuntime(f.codexRuntime)
				setArgs(approvedArgs)
				checkRuntime(f.codexRuntime2)
			}
			cleared, _ := proposalChanges(t, propose([]string{}, "remove-order", http.StatusCreated))
			call(testHandler.ApplyConfigApproval, http.MethodPost, cleared.ID, proof(cleared.ID)).Want(http.StatusOK)
			if len(storedOrder()) != 0 {
				t.Fatal("empty order retained a fallback position or authorization")
			}
		})
	}
}
