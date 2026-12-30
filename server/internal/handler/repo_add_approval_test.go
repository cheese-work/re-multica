package handler

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestRepoAddApprovalPasskeyBinding(t *testing.T) {
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "repo-passkey-test")
	enablePasskeys(t)
	owner, email := newTwoFactorUser(t)
	ownerKey, _ := enrollPasskey(t, owner, email)
	admin, _ := newTwoFactorUser(t)
	workspace := dbfx.Workspace(t, "Repo approval", "repo-approval-"+uuid.NewString())
	f := testutil.New(testPool, workspace, owner)
	f.Member(t, workspace, owner, "owner")
	f.Member(t, workspace, admin, "admin")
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
	call := func(handler http.HandlerFunc, userID, session string, primary bool, body any) *testutil.Response {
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
		return testutil.Call(t, handler, r)
	}
	begin := func(userID, session string, primary bool) *testutil.Response {
		return call(testHandler.BeginRepoAddApproval, userID, session, primary, nil)
	}
	apply := func(userID, session string, primary bool, proof SecondFactorRequest) *testutil.Response {
		return call(testHandler.ApplyRepoAddApproval, userID, session, primary,
			map[string]any{"ceremony": proof.Ceremony, "credential": proof.Credential})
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
		repoApprovalScope(proposal, "different-browser", period),
		repoApprovalScope(proposal, "owner-browser", changedPeriod),
		repoApprovalScope(revised, "owner-browser", period),
	} {
		if accepted, err := testHandler.acceptPasskey(ctx, parseUUID(owner), scope, proof); err != nil || accepted {
			t.Fatalf("wrong scope accepted = %v, err = %v", accepted, err)
		}
	}
	scope := repoApprovalScope(proposal, "owner-browser", period)
	if accepted, err := testHandler.acceptPasskey(ctx, parseUUID(owner), scope, proof); err != nil || !accepted {
		t.Fatalf("bound assertion accepted = %v, err = %v", accepted, err)
	}
	if accepted, err := testHandler.acceptPasskey(ctx, parseUUID(owner), scope, proof); err != nil || accepted {
		t.Fatalf("replayed assertion accepted = %v, err = %v", accepted, err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE workspace SET repos = '[{"url":"https://github.com/example/existing"}]' WHERE id = $1`, workspace); err != nil {
		t.Fatal(err)
	}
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
		saved, err := testHandler.Queries.GetRepoAddApproval(ctx, db.GetRepoAddApprovalParams{ID: parseUUID(id), WorkspaceID: ws.ID})
		if err != nil || saved.Status != "pending" || saved.AppliedBy.Valid || saved.AppliedAt.Valid {
			t.Fatalf("receipt recorded before commit: %+v, err = %v", saved, err)
		}
	})
	apply(owner, "owner-browser", true, proof).Want(http.StatusOK).JSON(&receipt)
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
