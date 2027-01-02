package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestMachineResumeWithOwnerPAT(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	t.Setenv("MULTICA_CONFIG_WRITE_MODE", "off")
	owner, _ := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	runtimeID := dbfx.Runtime(t, "pat-resume-machine", testutil.Cols{"owner_id": owner})
	dbfx.Exec(t, "UPDATE agent_runtime SET daemon_id=$1, paused_at=clock_timestamp(), pause_reason='Maintenance' WHERE id=$1", runtimeID)

	req := withURLParam(sessionRequest(owner, http.MethodPatch, "/", map[string]bool{
		"paused": false, "apply_to_machine": true,
	}), "runtimeId", runtimeID)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req = req.WithContext(middleware.WithPersonalAccessToken(req.Context(), middleware.PATAuth{UserID: owner}))
	testutil.Call(t, testHandler.UpdateAgentRuntime, req).Want(http.StatusOK)
	var resumed bool
	dbfx.QueryRow(t, "SELECT paused_at IS NULL AND pause_reason IS NULL FROM agent_runtime WHERE id=$1", runtimeID).Scan(&resumed)
	if !resumed {
		t.Fatal("machine remained paused after owner CLI resume")
	}
}

func TestMachinePausePasskeyApproval(t *testing.T) {
	enablePasskeys(t)
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "machine-pause-test")
	owner, email := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	admin, _ := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, admin, "admin")
	key, _ := enrollPasskey(t, owner, email)
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "machine-owner"}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	f := newProposalFixture(t)
	daemon := "machine-pause-" + f.taskID
	dbfx.Exec(t, "UPDATE agent_runtime SET daemon_id=$1, paused_at=clock_timestamp(), pause_reason='Earlier reason' WHERE id IN ($2,$3)", daemon, f.codexRuntime, f.claudeRuntime)
	dbfx.Cleanup(t, "DELETE FROM agent_config_proposal WHERE task_id=$1", f.taskID)

	propose := func(requestKey string, paused bool, pauseReason string, status int) *testutil.Response {
		t.Helper()
		body := map[string]any{"runtime_id": f.codexRuntime, "paused": paused, "reason": "Scheduled maintenance", "request_key": requestKey}
		if paused {
			body["pause_reason"] = pauseReason
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := withURLParam(f.request(string(raw)), "id", testWorkspaceID)
		r = r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: testUserID}))
		return testutil.Call(t, testHandler.CreateMachinePauseProposal, r).Want(status)
	}
	call := func(fn http.HandlerFunc, user string, credential middleware.CredentialType, id string, body any) *testutil.Response {
		t.Helper()
		r := withURLParams(sessionRequest(user, http.MethodPost, "/", body), "id", testWorkspaceID, "proposalId", id)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Workspace-ID", testWorkspaceID)
		r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), middleware.Principal{
			CredentialType: credential, UserID: user, Client: auth.SessionClientLogin,
		}))
		return testutil.Call(t, fn, r)
	}
	ownerCall := func(fn http.HandlerFunc, id string, body any) *testutil.Response {
		t.Helper()
		return call(fn, owner, middleware.CredentialSessionBearer, id, body)
	}
	proof := func(id string) map[string]any {
		t.Helper()
		var ceremony passkeyCeremony
		ownerCall(testHandler.BeginConfigApproval, id, nil).Want(http.StatusOK).JSON(&ceremony)
		return map[string]any{"ceremony": ceremony.Ceremony, "credential": key.get(t, ceremony.Options)}
	}
	assertState := func(paused bool, reason string) {
		t.Helper()
		var count int
		err := testPool.QueryRow(t.Context(), `SELECT count(*) FROM agent_runtime WHERE workspace_id=$1 AND daemon_id=$2
			AND (paused_at IS NOT NULL)=$3 AND pause_reason IS NOT DISTINCT FROM CASE WHEN $3 THEN $4::text ELSE NULL END`,
			testWorkspaceID, daemon, paused, reason).Scan(&count)
		if err != nil || count != 2 {
			t.Fatalf("both machine rows should match paused=%t, reason=%q: count=%d (%v)", paused, reason, count, err)
		}
	}
	list := func(user, query, id, source string) {
		t.Helper()
		r := withURLParam(sessionRequest(user, http.MethodGet, "/?"+query, nil), "id", testWorkspaceID)
		r.Header.Set("X-Workspace-ID", testWorkspaceID)
		r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), middleware.Principal{
			CredentialType: middleware.CredentialSessionBearer, UserID: user, Client: auth.SessionClientLogin,
		}))
		var locators []configApprovalLocator
		testutil.Call(t, testHandler.ListConfigApprovals, r).Want(http.StatusOK).JSON(&locators)
		for _, locator := range locators {
			if locator.ID == id && locator.SourceID == source {
				return
			}
		}
		t.Fatalf("machine approval %s missing from %s: %+v", id, query, locators)
	}
	patch := withURLParam(f.request(`{"paused":false,"apply_to_machine":true}`), "runtimeId", f.codexRuntime)
	if response := testutil.Call(t, testHandler.UpdateAgentRuntime, patch).Want(http.StatusForbidden); !strings.Contains(response.Body.String(), "--request") {
		t.Fatal("agent pause or resume refusal must point to the card command")
	}
	t.Run("generation disabled", func(t *testing.T) {
		t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "")
		r := withURLParam(f.request(`{"paused":false,"apply_to_machine":true}`), "runtimeId", f.codexRuntime)
		response := testutil.Call(t, testHandler.UpdateAgentRuntime, r).Want(http.StatusForbidden).Body.String()
		if strings.Contains(response, "--request") || !strings.Contains(response, "Runtimes") {
			t.Fatalf("expected manual machine controls: %s", response)
		}
	})
	propose("empty", true, "  ", http.StatusBadRequest)
	const exact = "  Replace disk — keep queued work  "
	view, changes := proposalChanges(t, propose("apply", true, exact, http.StatusCreated))
	list(owner, "issue_id="+f.issueID, view.ID, f.commentID)
	if changes["pause_reason"] != exact || changes["machine_name"] == "" || changes["active_runs"] != float64(1) {
		t.Fatalf("unexpected machine preview: %v", changes)
	}
	stale, _ := proposalChanges(t, propose("stale", true, "Stale reason", http.StatusCreated))
	otherRun := dbfx.Task(t, f.targetID, testutil.Cols{"runtime_id": f.claudeRuntime, "status": "running"})
	card := ownerCall(testHandler.GetConfigApproval, view.ID, nil).Want(http.StatusOK).Map()
	if card["changes"].(map[string]any)["active_runs"] != float64(2) {
		t.Fatalf("card should count runs started after filing: %v", card)
	}
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='completed' WHERE id=$1", otherRun)
	if card["status"] != "pending" || card["can_decide"] != true {
		t.Fatalf("unexpected current card: %v", card)
	}
	assertState(true, "Earlier reason")
	startedAt := func() time.Time {
		t.Helper()
		var at time.Time
		if err := testPool.QueryRow(t.Context(), "SELECT paused_at FROM agent_runtime WHERE id=$1", f.codexRuntime).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	before := startedAt()
	approved, staleProof := proof(view.ID), proof(stale.ID)
	for _, credential := range []middleware.CredentialType{middleware.CredentialTaskToken, middleware.CredentialPAT} {
		call(testHandler.ApplyConfigApproval, owner, credential, view.ID, approved).Want(http.StatusForbidden)
	}
	call(testHandler.ApplyConfigApproval, admin, middleware.CredentialSessionBearer, view.ID, approved).Want(http.StatusForbidden)
	lock, err := testPool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(t.Context())
	if _, err := lock.Exec(t.Context(), "SELECT id FROM agent_runtime WHERE id=$1 FOR NO KEY UPDATE", f.claudeRuntime); err != nil {
		t.Fatal(err)
	}
	busy := ownerCall(testHandler.ApplyConfigApproval, view.ID, approved).Want(http.StatusServiceUnavailable)
	if !strings.Contains(busy.Body.String(), "try again") {
		t.Fatalf("machine lock contention must be retryable: %s", busy.Body.String())
	}
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertState(true, "Earlier reason")
	receipt := ownerCall(testHandler.ApplyConfigApproval, view.ID, proof(view.ID)).Want(http.StatusOK).Map()
	if receipt["status"] != "applied" || receipt["continuation"].(map[string]any)["state"] != "scheduled" {
		t.Fatalf("unexpected receipt: %v", receipt)
	}
	assertState(true, exact)
	if !startedAt().Equal(before) {
		t.Fatal("replacing the reason reset the original pause timestamp")
	}
	ownerCall(testHandler.GetConfigApprovalReceipt, view.ID, nil).Want(http.StatusOK)
	card = ownerCall(testHandler.GetConfigApproval, stale.ID, nil).Want(http.StatusOK).Map()
	if card["status"] != "stale" || card["can_decide"] != false {
		t.Fatalf("unexpected stale card: %v", card)
	}
	ownerCall(testHandler.ApplyConfigApproval, stale.ID, staleProof).Want(http.StatusConflict)
	assertState(true, exact)
	resume, _ := proposalChanges(t, propose("resume", false, "", http.StatusCreated))
	ownerCall(testHandler.ApplyConfigApproval, resume.ID, proof(resume.ID)).Want(http.StatusOK)
	assertState(false, "")

	chat := dbfx.ChatSession(t, f.requesterID)
	var messageID string
	f.taskID, messageID = f.chatRun(t, chat)
	dbfx.Cleanup(t, "DELETE FROM agent_config_proposal WHERE task_id=$1", f.taskID)
	chatProposal, _ := proposalChanges(t, propose("chat-pause", true, exact, http.StatusCreated))
	list(testUserID, "chat_session_id="+chat, chatProposal.ID, messageID)
	var recipients []string
	dbfx.QueryRow(t, `SELECT array_agg(recipient_id::text) FROM inbox_item
		WHERE type = 'config_approval_requested' AND details->>'proposal_id' = $1`, chatProposal.ID).Scan(&recipients)
	if len(recipients) != 1 || recipients[0] != testUserID {
		t.Fatalf("only the chat owner should receive this approval: %v", recipients)
	}
}
