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

func TestAgentProfilePasskeyApproval(t *testing.T) {
	enablePasskeys(t)
	t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "profile-test")
	owner, email := newTwoFactorUser(t)
	admin, _ := newTwoFactorUser(t)
	member, _ := newTwoFactorUser(t)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	dbfx.Member(t, testWorkspaceID, admin, "admin")
	dbfx.Member(t, testWorkspaceID, member, "member")
	key, _ := enrollPasskey(t, owner, email)
	f := newProposalFixture(t)
	dbfx.Exec(t, "UPDATE agent SET description = 'Old profile', permission_mode = 'public_to' WHERE id = $1", f.targetID)
	dbfx.Insert(t, "agent_invocation_target", testutil.Cols{"agent_id": f.targetID, "target_type": "workspace", "target_id": testWorkspaceID})
	const proposal = `{"operation":"agent.profile.update.v1","description":"New profile","conversation_starters":[{"label":" CEO ","prompt":" Read the current decisions. "}],"reason":"Onboarding"}`
	propose := func(user, taskID, body string, want int) *testutil.Response {
		t.Helper()
		f.taskID = taskID
		r := f.request(body)
		r.Header.Set("X-User-ID", user)
		principal := middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: user}
		return testutil.Call(t, testHandler.CreateAgentConfigProposal, r.WithContext(middleware.WithPrincipal(r.Context(), principal))).Want(want)
	}
	issueRun := f.task(t, "running", testutil.Cols{"originator_user_id": admin})
	created := propose(admin, issueRun, proposal, http.StatusCreated).Map()
	if created["changes"] != nil || strings.Contains(created["status"].(string), "New profile") {
		t.Fatalf("task response disclosed a profile diff: %v", created)
	}
	id := created["id"].(string)
	retry := propose(admin, issueRun, proposal, http.StatusOK).Map()
	if retry["id"] != id || retry["changes"] != nil {
		t.Fatalf("retry changed the proposal: %v", retry)
	}
	memberRun := f.task(t, "running", testutil.Cols{"originator_user_id": member})
	propose(member, memberRun, proposal, http.StatusForbidden)
	stale := propose(admin, issueRun, strings.Replace(proposal, "New profile", "Stale profile", 1), http.StatusCreated).Map()["id"].(string)
	declined := propose(admin, issueRun, strings.Replace(proposal, "New profile", "Declined profile", 1), http.StatusCreated).Map()["id"].(string)
	for name, input := range map[string]string{
		"description": strings.Replace(proposal, "New profile", strings.Repeat("ắ", 256), 1),
		"label":       strings.Replace(proposal, " CEO ", strings.Repeat("ắ", 81), 1),
		"prompt":      strings.Replace(proposal, " Read the current decisions. ", strings.Repeat("ắ", 4001), 1),
		"count":       strings.Replace(proposal, `[{"label":" CEO ","prompt":" Read the current decisions. "}]`, "["+strings.TrimSuffix(strings.Repeat(`{"label":"x","prompt":"y"},`, 4), ",")+"]", 1),
		"mixed":       strings.Replace(proposal, `"reason":`, `"model":"gpt-5.5","reason":`, 1),
	} {
		t.Run(name, func(t *testing.T) { propose(admin, issueRun, input, http.StatusBadRequest) })
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "profile-owner-session"}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	call := func(user string, credential middleware.CredentialType, endpoint http.HandlerFunc, method, path, id string, body any) *testutil.Response {
		t.Helper()
		r := withURLParams(sessionRequest(user, method, path, body), "id", testWorkspaceID, "proposalId", id)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Workspace-ID", testWorkspaceID)
		ctx := middleware.WithPrincipal(r.Context(), middleware.Principal{CredentialType: credential, UserID: user, Client: auth.SessionClientLogin})
		if credential == middleware.CredentialSessionBearer {
			ctx = middleware.WithLoginSession(ctx)
		}
		return testutil.Call(t, endpoint, r.WithContext(ctx))
	}
	session := middleware.CredentialSessionBearer
	for _, user := range []string{owner, admin, member} {
		var workspaces []WorkspaceResponse
		call(user, session, testHandler.ListWorkspaces, http.MethodGet, "/", "", nil).Want(http.StatusOK).JSON(&workspaces)
		index := slices.IndexFunc(workspaces, func(ws WorkspaceResponse) bool { return ws.ID == testWorkspaceID })
		if index < 0 || workspaces[index].ActionAccess == nil || workspaces[index].ActionAccess.Approve != (user == owner) {
			t.Fatalf("wrong workspace approval access for %s", user)
		}
	}
	chat := dbfx.ChatSession(t, f.requesterID, testutil.Cols{"creator_id": admin})
	chatRun, _ := f.chatRun(t, chat, testutil.Cols{"originator_user_id": admin})
	chatProposal := propose(admin, chatRun, strings.Replace(proposal, "New profile", "Chat profile", 1), http.StatusCreated).Map()["id"].(string)
	checkNotice := func(proposalID string) {
		t.Helper()
		var recipients []string
		var safe bool
		dbfx.QueryRow(t, `SELECT array_agg(recipient_id::text), bool_and(details = jsonb_build_object('proposal_id', $1::text))
			FROM inbox_item WHERE type = 'config_approval_requested' AND details->>'proposal_id' = $1`, proposalID).Scan(&recipients, &safe)
		if len(recipients) != 2 || !slices.Contains(recipients, owner) || !slices.Contains(recipients, testUserID) || !safe {
			t.Fatalf("approval notification recipients = %v, safe details = %v", recipients, safe)
		}
	}
	checkNotice(id)
	checkNotice(chatProposal)
	var locators []configApprovalLocator
	list := "/?issue_id=" + f.issueID
	call(owner, session, testHandler.ListConfigApprovals, http.MethodGet, list, "", nil).Want(http.StatusOK).JSON(&locators)
	if !slices.ContainsFunc(locators, func(row configApprovalLocator) bool {
		return row.ID == id && row.SourceID == f.commentID
	}) || slices.ContainsFunc(locators, func(row configApprovalLocator) bool { return row.ID == chatProposal }) {
		t.Fatalf("invalid source locators: %v", locators)
	}
	call(owner, session, testHandler.ListConfigApprovals, http.MethodGet, "/?chat_session_id="+chat, "", nil).Want(http.StatusForbidden)
	ownerChat := dbfx.ChatSession(t, f.requesterID, testutil.Cols{"creator_id": owner})
	ownerChatRun, ownerChatMessage := f.chatRun(t, ownerChat, testutil.Cols{"originator_user_id": owner})
	ownerChatProposal := propose(owner, ownerChatRun, proposal, http.StatusCreated).Map()["id"].(string)
	locators = nil
	call(owner, session, testHandler.ListConfigApprovals, http.MethodGet, "/?chat_session_id="+ownerChat, "", nil).Want(http.StatusOK).JSON(&locators)
	if len(locators) != 1 || locators[0].ID != ownerChatProposal || locators[0].SourceID != ownerChatMessage {
		t.Fatalf("invalid owner chat locators: %v", locators)
	}
	for _, proposalID := range []string{id, chatProposal} {
		card := call(owner, session, testHandler.GetConfigApproval, http.MethodGet, "/", proposalID, nil).Want(http.StatusOK).Map()
		if card["changes"] == nil || card["can_decide"] != true || card["source_id"] != nil {
			t.Fatalf("owner's card is missing the preview or includes the private source: %v", card)
		}
		preview := card["changes"].(map[string]any)
		if preview["before"].(map[string]any)["description"] != "Old profile" {
			t.Fatalf("bad before preview: %v", preview)
		}
	}
	for name, user := range map[string]string{"admin": admin, "member": member, "PAT": owner, "agent run": owner} {
		t.Run(name, func(t *testing.T) {
			credential := session
			if name == "PAT" {
				credential = middleware.CredentialPAT
			}
			if name == "agent run" {
				credential = middleware.CredentialTaskToken
			}
			call(user, credential, testHandler.ListConfigApprovals, http.MethodGet, list, "", nil).Want(http.StatusForbidden)
			card := call(user, credential, testHandler.GetConfigApproval, http.MethodGet, "/", id, nil).Want(http.StatusOK).Map()
			if len(card) != 2 || card["id"] != id || card["status"] != "pending" {
				t.Fatalf("non-owner saw more than the status: %v", card)
			}
			for _, endpoint := range []http.HandlerFunc{testHandler.BeginConfigApproval, testHandler.ApplyConfigApproval, testHandler.DeclineWorkspaceConfigApproval, testHandler.GetConfigApprovalReceipt} {
				call(user, credential, endpoint, http.MethodPost, "/", id, nil).Want(http.StatusForbidden)
			}
		})
	}
	begin := func(id string) map[string]any {
		t.Helper()
		var ceremony passkeyCeremony
		call(owner, session, testHandler.BeginConfigApproval, http.MethodPost, "/", id, nil).Want(http.StatusOK).JSON(&ceremony)
		return map[string]any{"ceremony": ceremony.Ceremony, "credential": key.get(t, ceremony.Options)}
	}
	staleProof := begin(stale)
	_ = begin(chatProposal)
	chatCard := call(admin, session, testHandler.GetConfigApproval, http.MethodGet, "/", chatProposal, nil).Want(http.StatusOK).Map()
	if len(chatCard) != 2 || chatCard["status"] != "pending" {
		t.Fatalf("chat originator saw more than the status: %v", chatCard)
	}
	call(member, session, testHandler.GetConfigApproval, http.MethodGet, "/", chatProposal, nil).Want(http.StatusNotFound)
	proof := begin(id)
	call(owner, session, testHandler.ApplyConfigApproval, http.MethodPost, "/", id, nil).Want(http.StatusBadRequest)
	call(owner, session, testHandler.DeclineWorkspaceConfigApproval, http.MethodPost, "/", declined, nil).Want(http.StatusOK)
	call(owner, session, testHandler.ApplyConfigApproval, http.MethodPost, "/", id, proof).Want(http.StatusOK)
	staleCard := call(owner, session, testHandler.GetConfigApproval, http.MethodGet, "/", stale, nil).Want(http.StatusOK).Map()
	if staleCard["status"] != "stale" || staleCard["can_decide"] != false {
		t.Fatalf("stale proposal still shows decision actions: %v", staleCard)
	}
	call(owner, session, testHandler.ApplyConfigApproval, http.MethodPost, "/", stale, staleProof).Want(http.StatusConflict)
	call(owner, session, testHandler.ApplyConfigApproval, http.MethodPost, "/", id, proof).Want(http.StatusConflict)
	applied := call(admin, session, testHandler.GetConfigApproval, http.MethodGet, "/", id, nil).Want(http.StatusOK).Map()
	if len(applied) != 2 || applied["status"] != "applied" {
		t.Fatalf("non-owner saw more than the outcome: %v", applied)
	}
	readback := call(owner, session, testHandler.GetConfigApprovalReceipt, http.MethodGet, "/", id, nil).Want(http.StatusOK).Map()
	if readback["status"] != "applied" || readback["applied_by"] != owner {
		t.Fatalf("bad receipt: %v", readback)
	}
	var description, label, prompt string
	dbfx.QueryRow(t, `SELECT description, conversation_starters->0->>'label', conversation_starters->0->>'prompt' FROM agent WHERE id = $1`, f.targetID).Scan(&description, &label, &prompt)
	if description != "New profile" || label != "CEO" || prompt != "Read the current decisions." {
		t.Fatalf("profile readback: %q, %q, %q", description, label, prompt)
	}
}
