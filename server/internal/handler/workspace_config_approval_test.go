package handler

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/golang-jwt/jwt/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestWorkspaceConfigWaitsForIndependentReview(t *testing.T) {
	enablePasskeys(t)
	owner, email := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	enrollPasskey(t, owner, email)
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
			begin := call(testHandler.BeginConfigApproval, http.MethodPost, id, nil).Want(http.StatusConflict)
			if !strings.Contains(begin.Body.String(), "independent review") {
				t.Fatalf("unexpected begin refusal: %s", begin.Body)
			}
			apply := call(testHandler.ApplyConfigApproval, http.MethodPost, id, nil).Want(http.StatusConflict)
			if !strings.Contains(apply.Body.String(), "independent review") {
				t.Fatalf("unexpected apply refusal: %s", apply.Body)
			}
			call(testHandler.ApplyConfigApproval, http.MethodPost, stale.ID, nil).Want(http.StatusConflict)
			call(testHandler.GetConfigApprovalReceipt, http.MethodGet, id, nil).Want(http.StatusNotFound)
			assertWorkspace("Old context", "", false)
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
	proposalID := view.ID
	call := func(fn http.HandlerFunc, method string, body any) *testutil.Response {
		t.Helper()
		r := withURLParams(sessionRequest(owner, method, "/", body), "id", testWorkspaceID, "proposalId", proposalID)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Workspace-ID", testWorkspaceID)
		r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()),
			middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: owner, Client: auth.SessionClientLogin}))
		return testutil.Call(t, fn, r)
	}
	readWorkspace := func() string {
		t.Helper()
		var state string
		if err := testPool.QueryRow(t.Context(), "SELECT jsonb_build_array(context, settings)::text FROM workspace WHERE id=$1", testWorkspaceID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := readWorkspace()
	for _, mixed := range []struct {
		name, extraSettings, extraInput string
	}{
		{name: "context", extraInput: `,"context":"New context"`},
		{name: "run_presets", extraSettings: `,"run_presets":{"` + f.targetID + `":null}`},
		{name: "run_preset_steps_false", extraSettings: `,"run_preset_steps":false`},
	} {
		t.Run(mixed.name, func(t *testing.T) {
			body := `{"settings":{"provider_limits":{"enabled":false}` + mixed.extraSettings +
				`},"reason":"Review mixed settings"` + mixed.extraInput + `}`
			request := withURLParam(f.request(body), "id", testWorkspaceID)
			request = request.WithContext(middleware.WithPrincipal(request.Context(),
				middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID}))
			mixedProposal, _ := proposalChanges(t, testutil.Call(t, testHandler.CreateWorkspaceConfigProposal, request).Want(http.StatusCreated))
			proposalID = mixedProposal.ID
			preview := call(testHandler.GetConfigApproval, http.MethodGet, nil).Want(http.StatusOK).Map()
			if preview["can_decide"] != false || preview["can_decline"] != true || preview["waiting_for_review"] != true || preview["provider_brake_impacts"] != nil {
				t.Fatalf("unexpected mixed proposal preview: %v", preview)
			}
			for _, handler := range []http.HandlerFunc{testHandler.BeginConfigApproval, testHandler.ApplyConfigApproval} {
				response := call(handler, http.MethodPost, nil).Want(http.StatusConflict)
				if !strings.Contains(response.Body.String(), workspaceSettingsWaiting) {
					t.Fatalf("unexpected mixed proposal refusal: %s", response.Body)
				}
			}
			var status string
			if err := testPool.QueryRow(t.Context(), "SELECT status FROM agent_config_proposal WHERE id=$1", proposalID).Scan(&status); err != nil || status != "pending" {
				t.Fatalf("mixed proposal should remain pending: %q (%v)", status, err)
			}
			if readWorkspace() != before {
				t.Fatal("mixed proposal changed workspace")
			}
		})
	}
	proposalID = view.ID
	nonOwner, _ := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, nonOwner, "member")
	for _, handler := range []http.HandlerFunc{testHandler.BeginConfigApproval, testHandler.ApplyConfigApproval} {
		request := withURLParams(sessionRequest(owner, http.MethodPost, "/", nil), "id", testWorkspaceID, "proposalId", proposalID)
		request = request.WithContext(middleware.WithPrincipal(request.Context(),
			middleware.Principal{CredentialType: middleware.CredentialPAT, UserID: owner}))
		testutil.Call(t, handler, request).Want(http.StatusForbidden)

		request = withURLParams(sessionRequest(nonOwner, http.MethodPost, "/", nil), "id", testWorkspaceID, "proposalId", proposalID)
		request.Header.Set("Authorization", "Bearer "+token)
		request = request.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(request.Context()),
			middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: nonOwner, Client: auth.SessionClientLogin}))
		testutil.Call(t, handler, request).Want(http.StatusForbidden)
	}
	preview := call(testHandler.GetConfigApproval, http.MethodGet, nil).Want(http.StatusOK).Map()
	if preview["can_decide"] != true || preview["can_decline"] != true || preview["waiting_for_review"] != nil {
		t.Fatalf("unexpected provider-only preview: %v", preview)
	}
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

func TestWorkspaceConfigStoresReviewIntentOnce(t *testing.T) {
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "review-intent")
	t.Setenv("MULTICA_WORKSPACE_SETTINGS_REVIEW", "true")
	f := newProposalFixture(t)
	dbfx.Cleanup(t, "DELETE FROM agent_config_proposal WHERE task_id=$1", f.taskID)
	for _, status := range []int{http.StatusCreated, http.StatusOK} {
		r := withURLParam(f.request(`{"context":"New context","reason":"Update context","request_key":"one"}`), "id", testWorkspaceID)
		r = r.WithContext(middleware.WithPrincipal(r.Context(),
			middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID}))
		testutil.Call(t, testHandler.CreateWorkspaceConfigProposal, r).Want(status)
	}
	var count int
	err := testPool.QueryRow(t.Context(), `SELECT count(*) FROM agent_config_proposal p
		WHERE p.task_id=$1 AND to_jsonb(p)->>'review_next_at' IS NOT NULL`, f.taskID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("want one persisted review intent, got %d (%v)", count, err)
	}
}

func TestReviewedWorkspaceSettingsPasskey(t *testing.T) {
	enablePasskeys(t)
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "reviewed-workspace")
	t.Setenv("MULTICA_WORKSPACE_SETTINGS_REVIEW", "true")
	f := newProposalFixture(t)
	dbfx.Cleanup(t, "DELETE FROM agent_config_proposal WHERE task_id=$1", f.taskID)
	dbfx.Exec(t, "UPDATE workspace SET context='original' WHERE id=$1", testWorkspaceID)
	dbfx.Cleanup(t, "UPDATE workspace SET context=NULL WHERE id=$1", testWorkspaceID)
	owner, email := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	key, _ := enrollPasskey(t, owner, email)
	session, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "review-owner"}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}

	propose := func(ctx string) string {
		r := withURLParam(f.request(`{"context":"`+ctx+`","reason":"Update context"}`), "id", testWorkspaceID)
		r = r.WithContext(middleware.WithPrincipal(r.Context(),
			middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID}))
		proposal, _ := proposalChanges(t, testutil.Call(t, testHandler.CreateWorkspaceConfigProposal, r).Want(http.StatusCreated))
		return proposal.ID
	}
	id := propose("revised")
	ownerCall := func(fn http.HandlerFunc, proposal string, body any) *testutil.Response {
		r := withURLParams(sessionRequest(owner, http.MethodPost, "/", body), "id", testWorkspaceID, "proposalId", proposal)
		r.Header.Set("Authorization", "Bearer "+session)
		r.Header.Set("X-Workspace-ID", testWorkspaceID)
		r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()),
			middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: owner, Client: auth.SessionClientLogin}))
		return testutil.Call(t, fn, r)
	}
	waiting := func(proposal string) {
		t.Helper()
		for _, handler := range []http.HandlerFunc{testHandler.BeginConfigApproval, testHandler.ApplyConfigApproval} {
			got := ownerCall(handler, proposal, nil).Want(http.StatusConflict)
			if !strings.Contains(got.Body.String(), workspaceSettingsWaiting) {
				t.Fatalf("expected waiting, got %s", got.Body)
			}
		}
		var state string
		dbfx.QueryRow(t, "SELECT context FROM workspace WHERE id=$1", testWorkspaceID).Scan(&state)
		if state != "original" {
			t.Fatalf("proposal changed the workspace while waiting: %q", state)
		}
	}
	dispatch := func() {
		t.Helper()
		if err := testHandler.routeWorkspaceSettingsReviews(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	assignment := func() string {
		t.Helper()
		var task string
		err := testPool.QueryRow(t.Context(), "SELECT coalesce(review_task_id::text,'') FROM agent_config_proposal WHERE id=$1", id).Scan(&task)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	receipt := func(task, runtime string, resumed bool) {
		t.Helper()
		dbfx.Exec(t, `INSERT INTO task_context_receipt(task_id,workspace_id,receipt)
			VALUES ($1,$2,jsonb_build_object('schema_version',1,'runtime',$3::text,'resumed_session',$4::bool))
			ON CONFLICT (task_id) DO UPDATE SET receipt=excluded.receipt`, task, testWorkspaceID, runtime, resumed)
	}
	waiting(id)
	dispatch()
	if assignment() != "" {
		t.Fatal("unknown author lab was dispatched")
	}
	dbfx.Exec(t, "UPDATE agent_task_queue SET started_at=now() WHERE id=$1", f.taskID)
	receipt(f.taskID, "codex", false)
	dbfx.Cleanup(t, "DELETE FROM task_context_receipt WHERE task_id=$1", f.taskID)
	dbfx.Exec(t, "UPDATE agent_config_proposal SET review_next_at=now() WHERE id=$1", id)
	dispatch()
	if assignment() != "" {
		t.Fatal("proposal was dispatched without an eligible runtime")
	}
	dbfx.Exec(t, `UPDATE agent_runtime SET metadata='{"capabilities":["workspace-config-review-v1"]}' WHERE id=$1`, f.claudeRuntime)
	reviewer := dbfx.Agent(t, "independent-workspace-reviewer", f.claudeRuntime)
	dbfx.Exec(t, "UPDATE agent_config_proposal SET review_next_at=now() WHERE id=$1", id)
	dispatch()
	reviewTask := assignment()
	if reviewTask == "" {
		t.Fatal("a newly eligible reviewer was not dispatched")
	}
	dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE id=$1", reviewTask)
	dbfx.Cleanup(t, "DELETE FROM task_context_receipt WHERE task_id=$1", reviewTask)
	dispatch()
	var queued int
	if err := testPool.QueryRow(t.Context(), "SELECT count(*) FROM agent_task_queue WHERE context->>'config_review'=$1 AND force_fresh_session", id).Scan(&queued); err != nil || queued != 1 || assignment() != reviewTask {
		t.Fatalf("expected one fresh review, got %d (%v)", queued, err)
	}
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='running',started_at=now() WHERE id=$1", reviewTask)
	mint := func(task, agent string) string {
		t.Helper()
		token, err := auth.GenerateAgentTaskToken()
		if err != nil {
			t.Fatal(err)
		}
		_, err = testHandler.Queries.CreateTaskToken(t.Context(), db.CreateTaskTokenParams{
			TokenHash: auth.HashToken(token), TaskID: parseUUID(task), AgentID: parseUUID(agent),
			WorkspaceID: parseUUID(testWorkspaceID), UserID: parseUUID(testUserID),
			ExpiresAt: pgtype.Timestamptz{Valid: true, Time: time.Now().Add(time.Hour)},
		})
		if err != nil {
			t.Fatal(err)
		}
		dbfx.Cleanup(t, "DELETE FROM task_token WHERE task_id=$1", task)
		return token
	}
	reviewerToken := mint(reviewTask, reviewer)
	filerToken := mint(f.taskID, f.requesterID)
	authenticated := middleware.Auth(testHandler.Queries, nil, nil)
	review := func(method, ws, task string, body any) *testutil.Response {
		token := reviewerToken
		if task == f.taskID {
			token = filerToken
		}
		path := "/api/workspaces/" + ws + "/confirmations/" + id + "/review"
		r := withURLParams(testutil.JSONRequest(method, path, body), "id", ws, "proposalId", id)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Workspace-ID", ws)
		return testutil.Call(t, authenticated(http.HandlerFunc(testHandler.WorkspaceSettingsReview)).ServeHTTP, r)
	}
	req := testutil.JSONRequest(http.MethodPost, "/api/issues", nil)
	req.Header.Set("Authorization", "Bearer "+reviewerToken)
	testutil.Call(t, authenticated(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("review credential reached an unrelated route")
	})).ServeHTTP, req).Want(http.StatusForbidden)

	review(http.MethodGet, testWorkspaceID, f.taskID, nil).Want(http.StatusNotFound)
	review(http.MethodGet, testWorkspaceID, reviewTask, nil).Want(http.StatusForbidden)
	waiting(id)
	receipt(reviewTask, "claude", true)
	review(http.MethodGet, testWorkspaceID, reviewTask, nil).Want(http.StatusForbidden)
	waiting(id)
	receipt(reviewTask, "unproven", false)
	review(http.MethodGet, testWorkspaceID, reviewTask, nil).Want(http.StatusForbidden)
	waiting(id)
	dbfx.Exec(t, "UPDATE agent_task_queue SET runtime_id=$2 WHERE id=$1", reviewTask, f.codexRuntime)
	receipt(reviewTask, "codex", false)
	review(http.MethodGet, testWorkspaceID, reviewTask, nil).Want(http.StatusForbidden)
	waiting(id)
	dbfx.Exec(t, "UPDATE agent_task_queue SET runtime_id=$2 WHERE id=$1", reviewTask, f.claudeRuntime)
	receipt(reviewTask, "claude", false)
	input := review(http.MethodGet, testWorkspaceID, reviewTask, nil).Want(http.StatusOK).Map()
	if !strings.Contains(string(mustJSONForReviewTest(t, input["changes"])), "revised") {
		t.Fatalf("review did not return the stored change: %v", input)
	}
	digest := input["digest"].(string)
	pass := map[string]string{"digest": digest, "decision": "pass"}
	review(http.MethodPost, testWorkspaceID, reviewTask, map[string]string{"digest": strings.Repeat("0", 64), "decision": "pass"}).Want(http.StatusBadRequest)
	waiting(id)
	review(http.MethodPost, "ffffffff-ffff-4fff-bfff-ffffffffffff", reviewTask, pass).Want(http.StatusForbidden)
	waiting(id)
	review(http.MethodPost, testWorkspaceID, reviewTask, pass).Want(http.StatusOK)
	another := propose("alternative")
	waiting(another)
	dbfx.Exec(t, `UPDATE agent_config_proposal
		SET review_verdict=jsonb_set(review_verdict,'{expires_at}',to_jsonb(now()-interval '1 second')) WHERE id=$1`, id)
	waiting(id)
	dbfx.Exec(t, `UPDATE agent_config_proposal SET review_verdict=jsonb_set(review_verdict,'{expires_at}',to_jsonb(expires_at)) WHERE id=$1`, id)

	// Try the reviewed digest against a new base. Neither handler may consume
	// an assertion or make any change when the saved revision is stale.
	dbfx.Exec(t, "UPDATE workspace SET context='changed base' WHERE id=$1", testWorkspaceID)
	for _, h := range []http.HandlerFunc{testHandler.BeginConfigApproval, testHandler.ApplyConfigApproval} {
		if got := ownerCall(h, id, nil).Want(http.StatusConflict); !strings.Contains(got.Body.String(), "no longer current") {
			t.Fatalf("stale revision response = %s", got.Body)
		}
	}
	dbfx.Exec(t, "UPDATE workspace SET context='original' WHERE id=$1", testWorkspaceID)

	var ceremony passkeyCeremony
	ownerCall(testHandler.BeginConfigApproval, id, nil).Want(http.StatusOK).JSON(&ceremony)
	proof := map[string]any{"ceremony": ceremony.Ceremony, "credential": key.get(t, ceremony.Options)}
	receipts := make(chan *testutil.Response, 2)
	for range 2 {
		go func() {
			receipts <- ownerCall(testHandler.ApplyConfigApproval, id, proof)
		}()
	}
	first := (<-receipts).Want(http.StatusOK).Body.String()
	second := (<-receipts).Want(http.StatusOK).Body.String()
	if replay := ownerCall(testHandler.ApplyConfigApproval, id, nil).Want(http.StatusOK).Body.String(); first != replay {
		t.Fatalf("lost-response retry returned a different receipt: %s", replay)
	}
	if first != second {
		t.Fatalf("Apply retry did not return the original receipt: %s / %s", first, second)
	}
	var state string
	if err := testPool.QueryRow(t.Context(), "SELECT context FROM workspace WHERE id=$1", testWorkspaceID).Scan(&state); err != nil || state != "revised" {
		t.Fatalf("workspace was not updated: %q (%v)", state, err)
	}
	ownerCall(testHandler.BeginConfigApproval, another, nil).Want(http.StatusConflict)
	ownerCall(testHandler.ApplyConfigApproval, another, nil).Want(http.StatusConflict)
}

func mustJSONForReviewTest(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
