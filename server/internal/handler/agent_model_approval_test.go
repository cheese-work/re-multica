package handler

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestAgentModelPasskeyApproval(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	enablePasskeys(t)
	enableAgentSecretsForTest(t, 0x53)
	owner, email := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	key, _ := enrollPasskey(t, owner, email)
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "model-owner-test"}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"off", "log"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MULTICA_CONFIG_WRITE_MODE", mode)
			t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "model-approval-test")
			f := newProposalFixture(t)
			const fixtureArg = "--token=fictional-stored-secret"
			plain, sealed, err := testHandler.sealAgentCustomArgs(parseUUID(testWorkspaceID), []byte(`["--search","`+fixtureArg+`"]`))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := testPool.Exec(t.Context(), `UPDATE agent SET thinking_level = NULL, service_tier = NULL,
				custom_args = $2, custom_args_sealed = $3 WHERE id = $1`, f.targetID, plain, sealed); err != nil {
				t.Fatal(err)
			}
			call := func(fn http.HandlerFunc, method, id string, body any) *testutil.Response {
				t.Helper()
				r := withURLParams(sessionRequest(owner, method, "/", body), "id", testWorkspaceID, "proposalId", id)
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("X-Workspace-ID", testWorkspaceID)
				principal := middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: owner, Client: auth.SessionClientLogin}
				r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), principal))
				return testutil.Call(t, fn, r)
			}
			propose := func(change string, want int) *testutil.Response {
				t.Helper()
				r := f.request(`{"operation":"agent.model-args.update.v1",` + change + `,"reason":"Review the model settings"}`)
				principal := middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID}
				r = r.WithContext(middleware.WithPrincipal(r.Context(), principal))
				return testutil.Call(t, testHandler.CreateAgentConfigProposal, r).Want(want)
			}
			readback := func(wantModel string, wantArgs ...string) {
				t.Helper()
				a, err := testHandler.Queries.GetAgent(t.Context(), parseUUID(f.targetID))
				if err != nil {
					t.Fatal(err)
				}
				args, err := testHandler.agentCustomArgs(a)
				if err != nil || a.Model.String != wantModel || !slices.Equal(args, wantArgs) {
					t.Fatalf("readback model=%q args count=%d err=%v", a.Model.String, len(args), err)
				}
			}
			proofFor := func(id string) map[string]any {
				t.Helper()
				var ceremony passkeyCeremony
				call(testHandler.BeginConfigApproval, http.MethodPost, id, nil).Want(http.StatusOK).JSON(&ceremony)
				return map[string]any{"ceremony": ceremony.Ceremony, "credential": key.get(t, ceremony.Options)}
			}
			propose(`"custom_args":["--token=fictional-proposal-token"]`, http.StatusBadRequest)
			propose(`"model":"unknown-model"`, http.StatusBadRequest)
			before := f.settings(t)
			model, _ := proposalChanges(t, propose(`"model":"gpt-5.4"`, http.StatusCreated))
			stale, _ := proposalChanges(t, propose(`"model":"gpt-5.4","custom_args":[]`, http.StatusCreated))
			if strings.Contains(string(stale.Changes), fixtureArg) || f.settings(t) != before {
				t.Fatal("proposal leaked a stored argument or modified agent settings")
			}
			proof := proofFor(model.ID)
			staleProof := proofFor(stale.ID)
			call(testHandler.ApplyConfigApproval, http.MethodPost, model.ID, proof).Want(http.StatusOK)
			readback("gpt-5.4", "--search", fixtureArg)
			call(testHandler.ApplyConfigApproval, http.MethodPost, stale.ID, staleProof).Want(http.StatusConflict)
			readback("gpt-5.4", "--search", fixtureArg)
			clear, _ := proposalChanges(t, propose(`"custom_args":[]`, http.StatusCreated))
			proof = proofFor(clear.ID)
			call(testHandler.ApplyConfigApproval, http.MethodPost, clear.ID, proof).Want(http.StatusOK)
			readback("gpt-5.4")
			call(testHandler.ApplyConfigApproval, http.MethodPost, clear.ID, proof).Want(http.StatusConflict)
			t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "")
			got := call(testHandler.GetConfigApprovalReceipt, http.MethodGet, clear.ID, nil).Want(http.StatusOK)
			if row := got.Map(); row["status"] != "applied" || row["target_agent_id"] != f.targetID || strings.Contains(got.Body.String(), fixtureArg) {
				t.Fatal("receipt is missing or revealed a stored argument")
			}
		})
	}
}
