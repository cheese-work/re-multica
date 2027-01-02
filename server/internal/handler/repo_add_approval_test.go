package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestRepoAddApprovalPasskeyBinding(t *testing.T) {
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "repo-passkey-test")
	enablePasskeys(t)
	owner, email := newTwoFactorUser(t)
	ownerKey, _ := enrollPasskey(t, owner, email)
	admin, _ := newTwoFactorUser(t)
	member, _ := newTwoFactorUser(t)
	workspace := dbfx.Workspace(t, "Repo approval", "repo-approval-"+uuid.NewString())
	f := testutil.New(testPool, workspace, owner)
	f.Member(t, workspace, owner, "owner")
	f.Member(t, workspace, admin, "admin")
	f.Member(t, workspace, member, "member")
	runtime := f.Runtime(t, "Repo approval runtime")
	agent := f.Agent(t, "Repo approval requester", runtime)
	issue := f.Issue(t, "Request a repository")
	comment := f.Comment(t, issue, "Please add a repository")
	task := f.Task(t, agent, testutil.Cols{
		"status": "completed", "runtime_id": runtime, "issue_id": issue,
		"originator_user_id": owner, "accountable_user_id": owner, "trigger_comment_id": comment,
	})
	ctx := t.Context()
	ws, err := testHandler.Queries.GetWorkspace(ctx, parseUUID(workspace))
	if err != nil {
		t.Fatal(err)
	}
	id := f.Insert(t, "agent_config_proposal", testutil.Cols{
		"workspace_id": workspace, "requester_agent_id": agent, "task_id": task,
		"source_kind": "comment", "source_id": comment, "reason": "Required by this issue",
		"request_key": "repo-approval", "input_digest": "saved-proposal-digest",
		"changes": `[{"url":"https://github.com/example/approval"}]`, "before_hash": sha256Hex(string(ws.Repos)),
		"operation": workspaceRepoAddOperation, "expires_at": time.Now().Add(time.Hour),
		"approval_generation": "repo-passkey-test",
	})
	request := func(userID, session string, primary bool, body any) *http.Request {
		t.Helper()
		r := withURLParams(sessionRequest(userID, http.MethodPost, "/", body), "id", workspace, "proposalId", id)
		r.Header.Set("X-Workspace-ID", workspace)
		jwtToken, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": session}).SignedString(auth.JWTSecret())
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+jwtToken)
		if primary {
			principal := middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: userID, Client: auth.SessionClientLogin}
			r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), principal))
		}
		return r
	}
	call := func(handler http.HandlerFunc, userID, session string, primary bool, body any) *testutil.Response {
		t.Helper()
		return testutil.Call(t, handler, request(userID, session, primary, body))
	}
	begin := func(userID, session string, primary bool) *testutil.Response {
		return call(testHandler.BeginConfigApproval, userID, session, primary, nil)
	}
	apply := func(userID, session string, primary bool, proof SecondFactorRequest) *testutil.Response {
		return call(testHandler.ApplyConfigApproval, userID, session, primary,
			map[string]any{"ceremony": proof.Ceremony, "credential": proof.Credential})
	}

	locate := func(userID string) *testutil.Response {
		r := request(userID, "browser", true, nil)
		r.URL.RawQuery = "issue_id=" + issue
		return testutil.Call(t, testHandler.ListConfigApprovals, r)
	}
	var locators []configApprovalLocator
	locate(owner).Want(http.StatusOK).JSON(&locators)
	if len(locators) != 1 || locators[0].ID != id || locators[0].SourceID != comment {
		t.Fatalf("owner repository locators = %+v", locators)
	}
	locate(admin).Want(http.StatusOK)
	if preview := call(testHandler.GetConfigApproval, admin, "admin-browser", true, nil).Want(http.StatusOK).Map(); len(preview) != 3 || preview["changes"] != nil || preview["can_decide"] != nil || preview["status"] != "pending" || preview["id"] != id {
		t.Fatalf("admin preview should only expose id and status: %+v", preview)
	}
	preview := func() map[string]any {
		return call(testHandler.GetConfigApproval, owner, "owner-browser", true, nil).Want(http.StatusOK).Map()
	}
	if got := preview(); got["operation"] != workspaceRepoAddOperation || got["can_decide"] != true || got["expires_at"] == nil {
		t.Fatalf("unexpected repository preview: %+v", got)
	}

	begin(owner, "owner-browser", false).Want(http.StatusForbidden)
	begin(admin, "admin-browser", true).Want(http.StatusForbidden)
	var ceremony passkeyCeremony
	begin(owner, "owner-browser", true).Want(http.StatusOK).JSON(&ceremony)
	if ceremony.Options.UserVerification != "required" {
		t.Fatalf("user verification is %q", ceremony.Options.UserVerification)
	}
	proof := SecondFactorRequest{Ceremony: ceremony.Ceremony, Credential: ownerKey.get(t, ceremony.Options)}
	proposal, err := testHandler.Queries.GetRepoAddApproval(ctx, db.GetRepoAddApprovalParams{ID: parseUUID(id), WorkspaceID: ws.ID})
	if err != nil {
		t.Fatal(err)
	}
	period, err := readTwoFactorPeriod(ctx, testHandler.Queries, parseUUID(owner))
	if err != nil {
		t.Fatal(err)
	}
	revised := proposal
	revised.BeforeHash = "different registry digest"
	changedPeriod := twoFactorPeriod{id: parseUUID(uuid.NewString())}
	for _, scope := range []passkeyCeremonyScope{
		{purpose: passkeyCeremonyVerify},
		configApprovalScope(proposal, "different-browser", period),
		configApprovalScope(proposal, "owner-browser", changedPeriod),
		configApprovalScope(revised, "owner-browser", period),
	} {
		if accepted, err := testHandler.acceptPasskey(ctx, parseUUID(owner), scope, proof); err != nil || accepted {
			t.Fatalf("wrong scope accepted = %v, err = %v", accepted, err)
		}
	}
	scope := configApprovalScope(proposal, "owner-browser", period)
	if accepted, err := testHandler.acceptPasskey(ctx, parseUUID(owner), scope, proof); err != nil || !accepted {
		t.Fatalf("bound assertion accepted = %v, err = %v", accepted, err)
	}
	if accepted, err := testHandler.acceptPasskey(ctx, parseUUID(owner), scope, proof); err != nil || accepted {
		t.Fatalf("replayed assertion accepted = %v, err = %v", accepted, err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE workspace SET repos = '[{"url":"https://github.com/example/existing"}]' WHERE id = $1`, workspace); err != nil {
		t.Fatal(err)
	}
	t.Run("owner sees a stale preview without decision actions", func(t *testing.T) {
		got := testutil.Call(t, testHandler.GetConfigApproval, request(owner, "owner-browser", true, nil)).Want(http.StatusOK).Map()
		if got["status"] != "stale" || got["can_decide"] != false || got["changes"] == nil {
			t.Fatalf("repository revision moved but the owner preview is incorrect: %+v", got)
		}
	})
	t.Run("member sees stale status without waiting details", func(t *testing.T) {
		got := testutil.Call(t, testHandler.GetConfigApproval, request(member, "member-browser", true, nil)).Want(http.StatusOK).Map()
		if got["status"] != "stale" || len(got) != 2 {
			t.Fatalf("stale member preview should expose only the id and status: %+v", got)
		}
	})
	t.Run("reminder rejects a stale request without notifying the owner", func(t *testing.T) {
		testutil.Call(t, testHandler.RemindConfigApproval, request(member, "member-browser", true, nil)).Want(http.StatusConflict)
		var count int
		dbfx.QueryRow(t, `SELECT count(*) FROM inbox_item
			WHERE title = 'Configuration approval reminder' AND details->>'proposal_id' = $1`, id).Scan(&count)
		if count != 0 {
			t.Fatalf("stale request generated %d reminders", count)
		}
	})

	begin(owner, "owner-browser", true).Want(http.StatusConflict)
	apply(owner, "owner-browser", true, proof).Want(http.StatusConflict)
	if _, err := testPool.Exec(ctx, `UPDATE workspace SET repos = '[{"url":"https://github.com/example/existing",
		"futureMetadata":{"keep":true}}]' WHERE id = $1`, workspace); err != nil {
		t.Fatal(err)
	}
	before, err := testHandler.Queries.GetWorkspace(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE agent_config_proposal SET before_hash = $2 WHERE id = $1`,
		id, sha256Hex(string(before.Repos))); err != nil {
		t.Fatal(err)
	}
	begin(owner, "owner-browser", true).Want(http.StatusOK).JSON(&ceremony)
	proof = SecondFactorRequest{Ceremony: ceremony.Ceremony, Credential: ownerKey.get(t, ceremony.Options)}
	apply(owner, "owner-browser", false, proof).Want(http.StatusForbidden)
	apply(admin, "admin-browser", true, proof).Want(http.StatusForbidden)
	apply(owner, "other-browser", true, proof).Want(http.StatusForbidden)
	readRepos := func() []json.RawMessage {
		t.Helper()
		registry, err := testHandler.Queries.GetWorkspace(ctx, ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		var repos []json.RawMessage
		if err := json.Unmarshal(registry.Repos, &repos); err != nil {
			t.Fatal(err)
		}
		return repos
	}
	unapplied := readRepos()
	if len(unapplied) != 1 {
		t.Fatalf("registry changed on refused approval: %s", unapplied)
	}
	var receipt struct {
		ID        string           `json:"id"`
		Status    string           `json:"status"`
		Repo      workspaceRepoRef `json:"repo"`
		AppliedBy string           `json:"applied_by"`
		AppliedAt time.Time        `json:"applied_at"`
	}
	t.Run("failed commit rolls back the append, receipt and proof", func(t *testing.T) {
		original := testHandler.TxStarter
		testHandler.TxStarter = rollbackOnCommitTxStarter{pool: testPool}
		defer func() { testHandler.TxStarter = original }()
		apply(owner, "owner-browser", true, proof).Want(http.StatusInternalServerError)
		if afterFailedCommit := readRepos(); !reflect.DeepEqual(unapplied, afterFailedCommit) {
			t.Fatalf("registry changed before commit: %s", afterFailedCommit)
		}
		if _, err := testHandler.Queries.GetIssueWakeup(ctx, db.GetIssueWakeupParams{ID: parseUUID(id), WorkspaceID: ws.ID}); !isNotFound(err) {
			t.Fatalf("found a continuation after commit failure: %v", err)
		}
		saved, err := testHandler.Queries.GetRepoAddApproval(ctx, db.GetRepoAddApprovalParams{ID: parseUUID(id), WorkspaceID: ws.ID})
		if err != nil || saved.Status != "pending" || saved.AppliedBy.Valid || saved.AppliedAt.Valid {
			t.Fatalf("receipt recorded before commit: %+v, err = %v", saved, err)
		}
	})
	results := make(chan *httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	for range 2 {
		r := request(owner, "owner-browser", true,
			map[string]any{"ceremony": proof.Ceremony, "credential": proof.Credential})
		go func() {
			<-start
			response := httptest.NewRecorder()
			testHandler.ApplyConfigApproval(response, r)
			results <- response
		}()
	}
	close(start)
	codes := make(map[int]int)
	for range 2 {
		response := <-results
		codes[response.Code]++
		if response.Code == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil {
				t.Error(err)
			}
		} else if response.Code != http.StatusConflict {
			t.Errorf("unexpected apply response %d: %s", response.Code, response.Body.String())
		}
	}
	if codes[http.StatusOK] != 1 || codes[http.StatusConflict] != 1 {
		t.Fatalf("concurrent apply statuses: %v", codes)
	}
	if receipt.ID != id || receipt.Status != "applied" || receipt.Repo.URL != "https://github.com/example/approval" ||
		receipt.AppliedBy != owner || receipt.AppliedAt.IsZero() {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	got := readRepos()
	if len(got) != 2 || !reflect.DeepEqual(got[0], unapplied[0]) || string(got[1]) != `{"url": "https://github.com/example/approval"}` {
		t.Fatalf("unexpected registry after approval: %s", got)
	}
	saved, err := testHandler.Queries.GetRepoAddApproval(ctx, db.GetRepoAddApprovalParams{ID: parseUUID(id), WorkspaceID: ws.ID})
	if err != nil || saved.Status != receipt.Status || uuidToString(saved.AppliedBy) != owner || !saved.AppliedAt.Time.Equal(receipt.AppliedAt) {
		t.Fatalf("stored receipt: %+v, err = %v", saved, err)
	}
	apply(owner, "owner-browser", true, proof).Want(http.StatusConflict)
	if replay := readRepos(); !reflect.DeepEqual(got, replay) {
		t.Fatalf("registry changed on replay: %s", replay)
	}
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "")
	begin(owner, "owner-browser", true).Want(http.StatusNotFound)
}

func TestRepoAddApprovalContinuationSources(t *testing.T) {
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "continuation-fixture")
	enablePasskeys(t)
	owner, email := newTwoFactorUser(t)
	key, _ := enrollPasskey(t, owner, email)
	outsider, _ := newTwoFactorUser(t)
	for _, tc := range []struct {
		name, mode, kind, issueStatus string
		full                          bool
	}{
		{"private_issue", "off", "comment", "in_progress", false},
		{"owner_chat", "log", "chat_message", "", false},
		{"done_issue", "log", "comment", "done", false},
		{"full_issue", "off", "comment", "in_progress", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MULTICA_CONFIG_WRITE_MODE", tc.mode)
			workspace := dbfx.Workspace(t, "Source replay", "repo-continuation-"+uuid.NewString())
			f := testutil.New(testPool, workspace, owner)
			f.Member(t, workspace, owner, "owner")
			f.Member(t, workspace, outsider, "owner")
			runtime := f.Runtime(t, "Continuation runtime")
			agent := f.Agent(t, "Continuation requester", runtime, testutil.Cols{"owner_id": owner})
			task := uuid.NewString()
			taskCols := testutil.Cols{"id": task, "status": "completed", "runtime_id": runtime,
				"originator_user_id": owner, "accountable_user_id": owner}
			var sourceID, issue, chat string
			if tc.kind == "comment" {
				project := f.Project(t, "Private source", testutil.Cols{"visibility": "private"})
				f.InsertNoID(t, "project_member", testutil.Cols{"project_id": project, "workspace_id": workspace,
					"user_id": owner, "added_by": owner}, "project_id = $1 AND user_id = $2", project, owner)
				issue = f.Issue(t, "Register a repository", testutil.Cols{"project_id": project, "status": tc.issueStatus})
				sourceID = f.Comment(t, issue, "Please add the repository")
				taskCols["issue_id"], taskCols["trigger_comment_id"] = issue, sourceID
				f.Task(t, agent, taskCols)
			} else {
				chat = f.ChatSession(t, agent)
				taskCols["chat_session_id"], taskCols["chat_input_task_id"] = chat, task
				f.Task(t, agent, taskCols)
				sourceID = f.Insert(t, "chat_message", testutil.Cols{"chat_session_id": chat, "task_id": task,
					"role": "user", "content": "Please add the repository"})
			}
			workspaceID := parseUUID(workspace)
			ws, err := testHandler.Queries.GetWorkspace(t.Context(), workspaceID)
			if err != nil {
				t.Fatal(err)
			}
			id := f.Insert(t, "agent_config_proposal", testutil.Cols{
				"workspace_id": workspace, "requester_agent_id": agent, "task_id": task,
				"source_kind": tc.kind, "source_id": sourceID, "reason": "Required by this run",
				"request_key": "fixture", "input_digest": "fixture-digest", "before_hash": sha256Hex(string(ws.Repos)),
				"changes": `[{"url":"https://github.com/example/continuation"}]`, "operation": workspaceRepoAddOperation,
				"expires_at": time.Now().Add(time.Hour), "approval_generation": "continuation-fixture",
			})
			call := func(endpoint http.HandlerFunc, method, user, proposal string, body any) *testutil.Response {
				t.Helper()
				token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "test-browser"}).SignedString(auth.JWTSecret())
				if err != nil {
					t.Fatal(err)
				}
				r := withURLParams(sessionRequest(user, method, "/", body), "id", workspace, "proposalId", proposal)
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("X-Workspace-ID", workspace)
				principal := middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: user, Client: auth.SessionClientLogin}
				r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), principal))
				return testutil.Call(t, endpoint, r)
			}
			var ceremony passkeyCeremony
			call(testHandler.BeginConfigApproval, http.MethodPost, owner, id, nil).Want(http.StatusOK).JSON(&ceremony)
			proof := map[string]any{"ceremony": ceremony.Ceremony, "credential": key.get(t, ceremony.Options)}
			call(testHandler.DeclineWorkspaceConfigApproval, http.MethodPost, outsider, id, nil).Want(http.StatusNotFound)
			call(testHandler.ApplyConfigApproval, http.MethodPost, outsider, id, proof).Want(http.StatusNotFound)
			if tc.full {
				_, err := testPool.Exec(t.Context(), `INSERT INTO issue_wakeup
					(id, workspace_id, issue_id, agent_id, created_by, kind, mode, instruction, next_fire_at)
					SELECT gen_random_uuid(), $1, $2, $3, $4, 'at', 'once', 'fixture', now() + interval '1 hour'
					FROM generate_series(1, 32)`, workspace, issue, agent, owner)
				if err != nil {
					t.Fatal(err)
				}
				response := call(testHandler.ApplyConfigApproval, http.MethodPost, owner, id, proof).Want(http.StatusConflict).Map()
				if response["code"] != "wakeup_capacity_exceeded" {
					t.Fatalf("apply did not explain the capacity conflict: %+v", response)
				}
				current, err := testHandler.Queries.GetWorkspace(t.Context(), workspaceID)
				if err != nil || string(current.Repos) != string(ws.Repos) {
					t.Fatalf("apply at capacity changed repos: %s, err = %v", current.Repos, err)
				}
				call(testHandler.GetConfigApprovalReceipt, http.MethodGet, owner, id, nil).Want(http.StatusNotFound)
				if _, err := testPool.Exec(t.Context(), `UPDATE issue_wakeup SET enabled = false WHERE id = (
					SELECT id FROM issue_wakeup WHERE issue_id = $1 AND enabled ORDER BY id LIMIT 1)`, issue); err != nil {
					t.Fatal(err)
				}
			}
			var immediate repoAddReceipt
			call(testHandler.ApplyConfigApproval, http.MethodPost, owner, id, proof).Want(http.StatusOK).JSON(&immediate)
			call(testHandler.DeclineWorkspaceConfigApproval, http.MethodPost, owner, id, nil).Want(http.StatusConflict)
			if tc.issueStatus == "done" && (immediate.Continuation.State != "unavailable" || immediate.Continuation.WakeupID != "") {
				t.Fatalf("apply on a done issue: %+v", immediate.Continuation)
			}
			t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "")
			var receipt struct {
				ID           string `json:"id"`
				AppliedBy    string `json:"applied_by"`
				Continuation struct {
					State  string `json:"state"`
					TaskID string `json:"task_id"`
				} `json:"continuation"`
			}
			read := func() {
				t.Helper()
				got := call(testHandler.GetConfigApprovalReceipt, http.MethodGet, outsider, id, nil).Want(http.StatusNotFound)
				missing := call(testHandler.GetConfigApprovalReceipt, http.MethodGet, outsider, uuid.NewString(), nil).Want(http.StatusNotFound)
				if got.Body.String() != missing.Body.String() {
					t.Fatal("hidden receipt is distinguishable from a missing ID")
				}
				call(testHandler.GetConfigApprovalReceipt, http.MethodGet, owner, id, nil).Want(http.StatusOK).JSON(&receipt)
			}
			read()
			if tc.issueStatus == "done" {
				if receipt.Continuation.State != "unavailable" || receipt.Continuation.TaskID != "" {
					t.Fatalf("readback on a done issue: %+v", receipt)
				}
				var wakeups int
				if err := testPool.QueryRow(t.Context(), `SELECT count(*) FROM issue_wakeup WHERE id = $1`, id).Scan(&wakeups); err != nil || wakeups != 0 {
					t.Fatalf("done issue continuation should not reserve a wakeup: %d, err = %v", wakeups, err)
				}
				return
			}
			if receipt.ID != id || receipt.AppliedBy != owner || receipt.Continuation.State != "scheduled" {
				t.Fatalf("receipt before dispatch: %+v", receipt)
			}
			if issue != "" {
				s := &service.IssueWakeupService{Tasks: testHandler.TaskService}
				for range 2 {
					if err := s.TickWorkspaces(t.Context(), workspaceID); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				s := &service.ChatWakeupService{Tasks: testHandler.TaskService}
				for range 2 {
					if err := s.Tick(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
			}
			read()
			if receipt.Continuation.State != "started" || receipt.Continuation.TaskID == "" || receipt.Continuation.TaskID == task {
				t.Fatalf("receipt after scheduler dispatch: %+v", receipt)
			}
			continued, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(receipt.Continuation.TaskID))
			if err != nil || continued.AgentID != parseUUID(agent) || continued.OriginatorUserID != parseUUID(owner) ||
				uuidToString(continued.IssueID) != issue || uuidToString(continued.ChatSessionID) != chat {
				t.Fatalf("wrong continued run: %+v, err = %v", continued, err)
			}
			if _, err := testPool.Exec(t.Context(), `UPDATE agent_task_queue SET status = 'cancelled' WHERE id = $1`, task); err != nil {
				t.Fatal(err)
			}
			read()
			if receipt.ID != id || receipt.AppliedBy != owner || receipt.Continuation.State != "started" {
				t.Fatalf("readback after source cancellation: %+v", receipt)
			}
			var count int
			if err := testPool.QueryRow(t.Context(), `SELECT count(*) FROM agent_task_queue WHERE agent_id = $1`, agent).Scan(&count); err != nil || count != 2 {
				t.Fatalf("expected source and one continuation, got %d, err = %v", count, err)
			}
		})
	}
}
