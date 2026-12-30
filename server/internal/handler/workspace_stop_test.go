package handler

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestWorkspaceStopPasskey(t *testing.T) {
	enablePasskeys(t)
	admin, email := newTwoFactorUser(t)
	key, _ := enrollPasskey(t, admin, email)
	member, _ := newTwoFactorUser(t)
	workspace := dbfx.Workspace(t, "Workspace Stop", "stop-"+uuid.NewString())
	dbfx.Member(t, workspace, admin, "admin")
	dbfx.Member(t, workspace, member, "member")

	request := func(id, session string, primary bool, body any) *http.Request {
		t.Helper()
		r := withURLParams(sessionRequest(id, http.MethodPost, "/", body), "id", workspace)
		r.Header.Set("X-Workspace-ID", workspace)
		signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sid": session}).SignedString(auth.JWTSecret())
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+signed)
		if primary {
			p := middleware.Principal{CredentialType: middleware.CredentialSessionBearer, UserID: id, Client: auth.SessionClientLogin}
			r = r.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(r.Context()), p))
		}
		return r
	}
	call := func(id, session string, primary, stopped bool, revision int, proof *SecondFactorRequest) *testutil.Response {
		t.Helper()
		return testutil.Call(t, testHandler.ConfirmWorkspaceStop, request(id, session, primary, map[string]any{
			"stopped": stopped, "revision": revision, "proof": proof,
		}))
	}
	assertState := func(stopped bool, revision int64) {
		t.Helper()
		state, err := testHandler.Queries.GetWorkspaceStop(t.Context(), parseUUID(workspace))
		if err != nil || state.Stopped != stopped || state.StopRevision != revision {
			t.Fatalf("Stop persisted as %+v, error %v, want stopped=%v revision=%d", state, err, stopped, revision)
		}
	}
	begin := func(stopped bool, revision int) SecondFactorRequest {
		t.Helper()
		var ceremony passkeyCeremony
		call(admin, "browser", true, stopped, revision, nil).Want(http.StatusOK).JSON(&ceremony)
		return SecondFactorRequest{Method: twoFactorMethodPasskey, Ceremony: ceremony.Ceremony, Credential: key.get(t, ceremony.Options)}
	}

	call(member, "member-browser", true, true, 0, nil).Want(http.StatusForbidden)
	call(admin, "task", false, true, 0, nil).Want(http.StatusForbidden)
	f := testutil.New(testPool, workspace, admin)
	runtime := f.Runtime(t, "Runtime")
	agent := f.Agent(t, "Agent", runtime)
	public := f.Issue(t, "Visible issue")
	private := f.Project(t, "Private project", testutil.Cols{"visibility": "private"})
	hidden := f.Issue(t, "Hidden issue", testutil.Cols{"project_id": private})
	for _, issue := range []string{public, hidden} {
		f.Task(t, agent, testutil.Cols{"status": "running", "runtime_id": runtime, "issue_id": issue})
	}

	on := begin(true, 0)
	call(admin, "other-browser", true, true, 0, &on).Want(http.StatusForbidden)
	assertState(false, 0)
	call(admin, "browser", true, true, 0, &on).Want(http.StatusOK)
	call(admin, "browser", true, true, 0, &on).Want(http.StatusConflict)
	assertState(true, 1)
	for _, viewer := range []struct {
		id     string
		titles []string
	}{{admin, []string{"Visible issue"}}, {member, []string{}}} {
		req := request(viewer.id, "browser", true, nil)
		req.Method = http.MethodGet
		var result struct {
			Runs []struct {
				Title string `json:"title"`
			} `json:"runs"`
		}
		testutil.Call(t, testHandler.GetWorkspaceStop, req).Want(http.StatusOK).JSON(&result)
		titles := make([]string, 0, len(result.Runs))
		for _, run := range result.Runs {
			titles = append(titles, run.Title)
		}
		if !reflect.DeepEqual(titles, viewer.titles) {
			t.Fatalf("ending runs = %v, want %v", titles, viewer.titles)
		}
	}

	off := begin(false, 1)
	call(admin, "browser", true, false, 1, &off).Want(http.StatusOK)
	assertState(false, 2)
}

func TestWorkspaceStopChatSend(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := t.Context()
	agentID := createHandlerTestAgent(t, "Stop chat "+uuid.NewString(), []byte("[]"))
	sessionID := createHandlerTestChatSession(t, agentID)
	workspaceID := parseUUID(testWorkspaceID)
	state, err := testHandler.Queries.GetWorkspaceStop(ctx, workspaceID)
	if err != nil || state.Stopped {
		t.Fatalf("test requires Stop off: %+v, %v", state, err)
	}
	onRevision, err := testHandler.Queries.SetWorkspaceStop(ctx, db.SetWorkspaceStopParams{
		ID: workspaceID, Stopped: true, StopRevision: state.StopRevision,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, err := testHandler.Queries.SetWorkspaceStop(context.Background(), db.SetWorkspaceStopParams{
			ID: workspaceID, Stopped: false, StopRevision: onRevision,
		})
		if err != nil {
			t.Errorf("restore test Stop state: %v", err)
		}
	})
	req := withURLParam(newRequest(http.MethodPost, "/", map[string]any{"content": "new turn"}), "sessionId", sessionID)
	var response struct{ Code string }
	testutil.Call(t, testHandler.SendChatMessage, withChatTestWorkspaceCtx(t, req)).Want(http.StatusConflict).JSON(&response)
	if response.Code != "workspace_stopped" {
		t.Fatalf("unexpected conflict code: %q", response.Code)
	}
}
