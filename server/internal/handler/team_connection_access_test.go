package handler

import (
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestTeamConnectionGrant(t *testing.T) {
	enablePasskeys(t)
	f := newRemoteAppsFixture(t)
	owner, email := newTwoFactorUser(t)
	key, _ := enrollPasskey(t, owner, email)
	dbfx.Member(t, testWorkspaceID, owner, "owner")
	admin := createTestUserAndMember(t, "admin")
	member, _ := ctxMember(appsReqAs(t, f.member, "GET", "/", nil).Context())
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": "browser"}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	request := func(user, source string, body any) *http.Request {
		r := appsReqAs(t, user, "PUT", "/", body)
		r.Header.Set("Authorization", "Bearer "+signed)
		if source == "task_token" {
			r.Header.Set("X-Actor-Source", source)
		}
		if source == "browser" {
			p := middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: user, Client: auth.SessionClientLogin}
			r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), p))
		}
		return r
	}
	change := func(user, source string, on bool, proof *SecondFactorRequest) *testutil.Response {
		r := withURLParam(request(user, source, map[string]any{"enabled": on, "proof": proof}), "memberId", uuidToString(member.ID))
		return testutil.Call(t, f.h.TeamConnectionAccess, r)
	}
	save := func(on bool) {
		var c passkeyCeremony
		change(owner, "browser", on, nil).Want(200).JSON(&c)
		proof := SecondFactorRequest{Method: twoFactorMethodPasskey, Ceremony: c.Ceremony, Credential: key.get(t, c.Options)}
		change(owner, "browser", on, &proof).Want(200)
		change(owner, "browser", on, &proof).Want(403)
	}
	connect := func(source string) *testutil.Response {
		return testutil.Call(t, f.h.ConnectTeamApp, request(f.member, source, map[string]string{"toolkit_slug": "mobbin"}))
	}
	assertOverview := func(source string, want bool) {
		t.Helper()
		var overview AppsOverviewResponse
		testutil.Call(t, f.h.GetAppsOverview, request(f.member, source, nil)).Want(200).JSON(&overview)
		if overview.CanManage || overview.CanConnectTeamApps != want {
			t.Fatalf("overview for %s: can_manage=%t can_connect_team_apps=%t, want false/%t",
				source, overview.CanManage, overview.CanConnectTeamApps, want)
		}
	}
	assertMemberAction := func(viewer string, want bool) {
		t.Helper()
		r := withURLParam(request(viewer, "browser", nil), "id", testWorkspaceID)
		var members []MemberWithUserResponse
		testutil.Call(t, f.h.ListMembersWithUser, r).Want(200).JSON(&members)
		for _, row := range members {
			if row.ID == uuidToString(member.ID) {
				if row.CanEditTeamAppAccess != want {
					t.Fatalf("can_edit_team_app_access=%t, want %t", row.CanEditTeamAppAccess, want)
				}
				return
			}
		}
		t.Fatal("member missing from the workspace list")
	}
	assertMemberAction(owner, true)
	assertMemberAction(admin, false)
	assertMemberAction(f.member, false)
	assertOverview("browser", false)
	change(admin, "browser", true, nil).Want(403)
	change(owner, "task_token", true, nil).Want(403)
	change(owner, "pat", true, nil).Want(403)
	connect("browser").Want(403)
	save(true)
	assertOverview("browser", true)
	assertOverview("pat", false)
	connect("task_token").Want(403)
	connect("pat").Want(403)
	testutil.Call(t, f.h.UpdateAppSettings, request(f.member, "browser", nil)).Want(403)
	var init ComposioConnectInitResponse
	connect("browser").Want(200).JSON(&init)
	redirect, err := url.Parse(init.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.h.ConnectedApps.CompleteRemoteConnect(t.Context(), redirect.Query().Get("state"), "auth-code", ""); err != nil {
		t.Fatal(err)
	}
	var id string
	if err = testPool.QueryRow(t.Context(), "SELECT id FROM remote_app_connection WHERE owner_id=$1 AND app_slug='mobbin' AND status='active'", testWorkspaceID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	disconnect := func() *testutil.Response {
		return testutil.Call(t, f.h.DisconnectTeamApp, withURLParam(request(f.member, "browser", nil), "id", id))
	}
	disconnect().Want(204)
	connect("browser").Want(200).JSON(&init)
	redirect, err = url.Parse(init.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	clearTeamAccounts(t)
	svc, fake := newTeamConnectService(t, f.h)
	if _, err := svc.BeginTeamConnect(t.Context(), member.WorkspaceID, member.UserID, "notion", "", false); err != nil {
		t.Fatal(err)
	}
	state := fake.state(t)
	save(false)
	assertOverview("browser", false)
	if _, err := svc.CompleteCallback(t.Context(), state, "success", "ca_lost_access"); !errors.Is(err, errAppManagerRequired) {
		t.Fatalf("expected permission refusal, got %v", err)
	}
	if rows := teamAccountRows(t); len(rows) != 0 {
		t.Fatalf("revoked member created local connection: %v", rows)
	}
	if len(fake.revoked) != 1 || fake.revoked[0] != "ca_lost_access" {
		t.Fatalf("expected upstream revocation, got %v", fake.revoked)
	}

	existing := seedTeamAccount(t, "notion", "active")
	var tracked string
	dbfx.QueryRow(t, "SELECT connected_account_id FROM workspace_composio_connection WHERE id=$1", existing).Scan(&tracked)
	if _, err := svc.CompleteCallback(t.Context(), state, "success", tracked); !errors.Is(err, errAppManagerRequired) {
		t.Fatalf("expected permission refusal on replay, got %v", err)
	}
	if len(fake.revoked) != 1 || teamAccountRows(t)[tracked] != "active" {
		t.Fatal("refused callback disturbed a tracked account")
	}
	disconnect().Want(403)

	connect("browser").Want(403)
	if _, err = f.h.ConnectedApps.CompleteRemoteConnect(t.Context(), redirect.Query().Get("state"), "auth-code", ""); err == nil {
		t.Fatal("revoked callback admitted")
	}

	if err := f.h.Queries.DeleteMember(t.Context(), member.ID); err != nil {
		t.Fatal(err)
	}
	if n := dbfx.Count(t, "SELECT count(*) FROM team_connection_access WHERE member_id=$1", member.ID); n != 0 {
		t.Fatal("removed membership retained its connection setting")
	}
}
