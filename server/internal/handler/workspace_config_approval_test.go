package handler

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestWorkspaceConfigPasskeyApproval(t *testing.T) {
	enablePasskeys(t)
	owner, email := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	key, _ := enrollPasskey(t, owner, email)
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "workspace-config-owner"}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"off", "log"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MULTICA_CONFIG_WRITE_MODE", mode)
			t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "workspace-config-test")
			f := newProposalFixture(t)
			dbfx.Exec(t, "UPDATE workspace SET context = 'Old context', settings = '{\"future\":{\"keep\":true}}' WHERE id=$1", testWorkspaceID)
			dbfx.Cleanup(t, "UPDATE workspace SET context = NULL, settings = '{}' WHERE id=$1", testWorkspaceID)
			dbfx.Cleanup(t, "DELETE FROM agent_config_proposal WHERE task_id=$1", f.taskID)
			propose := func(body string, taskToken bool, status int) *testutil.Response {
				t.Helper()
				r := withURLParam(f.request(body), "id", testWorkspaceID)
				if taskToken {
					r = r.WithContext(middleware.WithPrincipal(r.Context(),
						middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID}))
				}
				return testutil.Call(t, testHandler.CreateWorkspaceConfigProposal, r).Want(status)
			}
			payload := func(model, effort, requestKey string) string {
				t.Helper()
				raw, err := json.Marshal(map[string]any{
					"context": "New context", "reason": "Update context and run presets", "request_key": requestKey,
					"settings": map[string]any{"run_preset_steps": true, "run_presets": map[string]any{
						f.targetID: map[string]any{"revision": "r1", "runtime_id": f.codexRuntime,
							"tiers": map[string]any{"balanced": map[string]string{"revision": "v1", "model": model, "effort": effort}}},
					}},
				})
				if err != nil {
					t.Fatal(err)
				}
				return string(raw)
			}
			propose(payload("gpt-5.4", "high", "invalid-effort"), true, http.StatusBadRequest)
			propose(`{"context":"New","settings":{"repos":[]},"reason":"Mixed request"}`, true, http.StatusBadRequest)
			propose(`{"context":null,"reason":"Unknown clear semantics"}`, true, http.StatusBadRequest)
			if rejected := propose(`{"context":"mul_fixture_secret","reason":"Do not disclose token"}`, true, http.StatusBadRequest); strings.Contains(rejected.Body.String(), "mul_fixture_secret") {
				t.Fatal("proposal disclosed a credential")
			}
			propose(payload("gpt-5.5", "high", "approved"), false, http.StatusForbidden)
			body := payload("gpt-5.5", "high", "approved")
			created := propose(body, true, http.StatusCreated)
			if got := propose(body, true, http.StatusOK); got.Body.String() != created.Body.String() {
				t.Fatal("proposal retry did not return the original diff")
			}
			propose(payload("gpt-5.4", "low", "approved"), true, http.StatusConflict)
			view, changes := proposalChanges(t, created)
			if changes["before"].(map[string]any)["context"] != "Old context" ||
				changes["after"].(map[string]any)["context"] != "New context" ||
				strings.Contains(created.Body.String(), "future") {
				t.Fatalf("preview disclosed settings outside the diff or missed the context: %v", changes)
			}
			stale, _ := proposalChanges(t, propose(payload("gpt-5.5", "high", "stale"), true, http.StatusCreated))
			assertWorkspace := func(context, change string, enabled bool) {
				t.Helper()
				var matches bool
				err := testPool.QueryRow(t.Context(), `SELECT context = $2 AND settings->'future' = '{"keep":true}'::jsonb
					AND COALESCE((settings->>'run_preset_steps')::bool, false) = $3
					AND COALESCE(settings #>> ARRAY['run_presets', $4, 'tiers', 'balanced', 'model'], '') = $5
					FROM workspace WHERE id=$1`, testWorkspaceID, context, enabled, f.targetID, change).Scan(&matches)
				if err != nil || !matches {
					t.Fatalf("unexpected workspace state: %v (%v)", matches, err)
				}
			}

			assertWorkspace("Old context", "", false)
			id := view.ID
			call := func(fn http.HandlerFunc, method, id string, body any) *testutil.Response {
				t.Helper()
				r := withURLParams(sessionRequest(owner, method, "/", body), "id", testWorkspaceID, "proposalId", id)
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("X-Workspace-ID", testWorkspaceID)
				r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()),
					middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: owner, Client: auth.SessionClientLogin}))
				return testutil.Call(t, fn, r)
			}
			declined, _ := proposalChanges(t, propose(payload("gpt-5.5", "high", "declined"), true, http.StatusCreated))
			call(testHandler.DeclineWorkspaceConfigApproval, http.MethodPost, declined.ID, nil).Want(http.StatusOK)
			call(testHandler.BeginConfigApproval, http.MethodPost, declined.ID, nil).Want(http.StatusConflict)
			proof := func(id string) map[string]any {
				t.Helper()
				var ceremony passkeyCeremony
				call(testHandler.BeginConfigApproval, http.MethodPost, id, nil).Want(http.StatusOK).JSON(&ceremony)
				return map[string]any{"ceremony": ceremony.Ceremony, "credential": key.get(t, ceremony.Options)}
			}
			validProof, staleProof := proof(id), proof(stale.ID)
			t.Run("rollback", func(t *testing.T) {
				original := testHandler.TxStarter
				testHandler.TxStarter = rollbackOnCommitTxStarter{pool: testPool}
				defer func() { testHandler.TxStarter = original }()
				call(testHandler.ApplyConfigApproval, http.MethodPost, id, validProof).Want(http.StatusInternalServerError)
				assertWorkspace("Old context", "", false)
				call(testHandler.GetConfigApprovalReceipt, http.MethodGet, id, nil).Want(http.StatusNotFound)
			})
			call(testHandler.ApplyConfigApproval, http.MethodPost, id, validProof).Want(http.StatusOK)
			assertWorkspace("New context", "gpt-5.5", true)
			call(testHandler.ApplyConfigApproval, http.MethodPost, stale.ID, staleProof).Want(http.StatusConflict)
			call(testHandler.ApplyConfigApproval, http.MethodPost, id, validProof).Want(http.StatusConflict)
			receipt := call(testHandler.GetConfigApprovalReceipt, http.MethodGet, id, nil).Want(http.StatusOK).Map()
			if receipt["applied_by"] != owner || receipt["continuation"].(map[string]any)["state"] != "scheduled" {
				t.Fatalf("unexpected recovered receipt: %v", receipt)
			}
		})
	}
}

func TestProviderBrakeRequiresOwnerConfirmation(t *testing.T) {
	enablePasskeys(t)
	t.Setenv("MULTICA_CONFIG_WRITE_MODE", "off")
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "provider-brake-test")
	owner, email := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	key, _ := enrollPasskey(t, owner, email)
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "provider-brake-owner"}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	f := newProposalFixture(t)
	dbfx.Cleanup(t, "DELETE FROM agent_config_proposal WHERE task_id=$1", f.taskID)
	dbfx.Cleanup(t, "UPDATE workspace SET settings=settings-'provider_limits' WHERE id=$1", testWorkspaceID)
	r := withURLParam(f.request(`{"settings":{"provider_limits":{"enabled":true,"codex":{"mode":"saver","reason":"Capacity","until":"2099-01-01T00:00:00Z"}}},"reason":"Review provider brake"}`), "id", testWorkspaceID)
	r = r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID}))
	view, _ := proposalChanges(t, testutil.Call(t, testHandler.CreateWorkspaceConfigProposal, r).Want(http.StatusCreated))
	call := func(fn http.HandlerFunc, method string, body any) *testutil.Response {
		t.Helper()
		r := withURLParams(sessionRequest(owner, method, "/", body), "id", testWorkspaceID, "proposalId", view.ID)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Workspace-ID", testWorkspaceID)
		r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()),
			middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: owner, Client: auth.SessionClientLogin}))
		return testutil.Call(t, fn, r)
	}
	preview := call(testHandler.GetConfigApproval, http.MethodGet, nil).Want(http.StatusOK).Map()
	impacted := preview["provider_brake_impacts"].([]any)
	var confirmations []string
	for _, row := range impacted {
		agent := row.(map[string]any)
		confirmations = append(confirmations, agent["provider"].(string)+"/"+agent["agent_id"].(string))
	}
	if !slices.Contains(confirmations, "codex/"+f.targetID) {
		t.Fatalf("missing fixture agent: %v", impacted)
	}
	var ceremony passkeyCeremony
	call(testHandler.BeginConfigApproval, http.MethodPost, nil).Want(http.StatusOK).JSON(&ceremony)
	proof := map[string]any{"ceremony": ceremony.Ceremony, "credential": key.get(t, ceremony.Options)}
	refused := call(testHandler.ApplyConfigApproval, http.MethodPost, proof).Want(http.StatusConflict).Map()
	if refused["code"] != "provider_brake_confirmation_required" || !reflect.DeepEqual(refused["provider_brake_impacts"], impacted) {
		t.Fatalf("preview and refusal disagree: %v / %v", preview, refused)
	}
	var active bool
	if err := testPool.QueryRow(t.Context(), "SELECT settings ? 'provider_limits' FROM workspace WHERE id=$1", testWorkspaceID).Scan(&active); err != nil || active {
		t.Fatalf("brake applied without confirmation: %v, %v", active, err)
	}
	proof["provider_brake_confirmations"] = confirmations
	call(testHandler.ApplyConfigApproval, http.MethodPost, proof).Want(http.StatusOK)
	if err := testPool.QueryRow(t.Context(), `SELECT (settings #> '{provider_limits,codex,hold_agents}') ? $2
        FROM workspace WHERE id=$1`, testWorkspaceID, f.targetID).Scan(&active); err != nil || !active {
		t.Fatalf("confirmed brake did not hold the agent: %v, %v", active, err)
	}
}
