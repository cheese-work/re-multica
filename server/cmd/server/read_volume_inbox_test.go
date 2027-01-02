package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/realtime"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestReadVolumeOwnerInbox(t *testing.T) {
	redisURL := os.Getenv("REDIS_TEST_URL")
	if redisURL == "" {
		t.Skip("REDIS_TEST_URL not set")
	}
	t.Setenv("REDIS_URL", "")
	t.Setenv("RATE_LIMIT_API_REDIS_URL", redisURL)
	t.Setenv("RATE_LIMIT_API_ACTION", "observe")
	rdb := newAPIRateLimitRedisClient(nil)
	if rdb == nil {
		t.Fatal("no test Redis client")
	}
	t.Cleanup(func() { _ = rdb.Close() })

	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	f.WorkspaceID = f.Workspace(t, "Read volume inbox", "read-volume-inbox-"+uuid.NewString())
	f.Cleanup(t, `DELETE FROM inbox_item WHERE workspace_id = $1`, f.WorkspaceID)
	f.Issue(t, "Issue returned by the read")
	member := func(role string) (user, session string) {
		t.Helper()
		user = f.User(t, role, "volume-"+uuid.NewString()+"@example.test")
		f.Member(t, f.WorkspaceID, user, role)
		session, err := generateTestJWT(user, "", role)
		if err != nil {
			t.Fatal(err)
		}
		return user, session
	}
	firstOwnerID, firstOwner := member("owner")
	secondOwnerID, secondOwner := member("owner")
	readerName, readerEmail := "Example Reader", "volume-"+uuid.NewString()+"@example.test"
	reader := f.User(t, readerName, readerEmail)
	f.Member(t, f.WorkspaceID, reader, "member")
	readerSession, err := generateTestJWT(reader, "", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, adminSession := member("admin")
	otherWorkspace := f.Workspace(t, "Another read workspace", "read-other-"+uuid.NewString())
	otherOwner := f.User(t, "Other owner", "volume-"+uuid.NewString()+"@example.test")
	f.Member(t, otherWorkspace, otherOwner, "owner")
	f.Member(t, otherWorkspace, reader, "member")
	f.Cleanup(t, `DELETE FROM inbox_item WHERE workspace_id = $1`, otherWorkspace)

	ownerFixture := *f
	ownerFixture.UserID = firstOwnerID
	runtimeID := ownerFixture.Runtime(t, "Inbox test runtime")
	agent := ownerFixture.Agent(t, "Inbox test agent", runtimeID)
	taskID := ownerFixture.Task(t, agent, dbfx.Cols{"runtime_id": runtimeID, "status": "running",
		"originator_user_id": firstOwnerID, "accountable_user_id": firstOwnerID})
	taskToken := mintInboxTaskToken(t, &ownerFixture, taskID, agent)
	ciToken := mintScopedPATDirect(t, reader, nil, f.WorkspaceID)

	bus := events.New()
	broadcaster := &fakeBroadcaster{}
	registerListeners(bus, broadcaster)
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), bus, analytics.NoopClient{}, nil,
		RouterOptions{APIRateLimitRedis: rdb})
	call := func(method, path, token, workspace string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		if workspace != "" {
			req.Header.Set("X-Workspace-ID", workspace)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	requireOK := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	key := "mul:api:read-volume:" + reader
	t.Cleanup(func() { _ = rdb.Del(context.Background(), key).Err() })
	primeBurst := func() {
		t.Helper()
		// Prime just below the absolute threshold with the bytes from the
		// earlier responses, then trip it through a real authenticated read.
		if err := rdb.HSet(t.Context(), key, "slot", time.Now().Unix()/300+1, "bytes", (200<<20)-1,
			"reads", 1, "baseline", 0, "alerted", 0).Err(); err != nil {
			t.Fatal(err)
		}
	}
	alerts := func(token, path string) []handler.InboxItemResponse {
		t.Helper()
		var items []handler.InboxItemResponse
		if err := json.Unmarshal([]byte(requireOK(call(http.MethodGet, path, token, f.WorkspaceID))), &items); err != nil {
			t.Fatal(err)
		}
		var result []handler.InboxItemResponse
		for _, item := range items {
			if item.Type == "read_volume_alert" {
				result = append(result, item)
			}
		}
		return result
	}
	read := func() string {
		t.Helper()
		return requireOK(call(http.MethodGet, "/api/issues", readerSession, f.WorkspaceID))
	}

	normalBody := read()
	requireOK(call(http.MethodGet, "/api/issues", taskToken, f.WorkspaceID))
	requireOK(call(http.MethodGet, "/api/issues", ciToken, f.WorkspaceID))
	requireOK(call(http.MethodGet, "/api/search-index/snapshot", firstOwner, f.WorkspaceID))
	requireOK(call(http.MethodGet, "/api/issues", readerSession, otherWorkspace))
	if got := alerts(firstOwner, "/api/inbox?fresh=1"); len(got) != 0 {
		t.Fatalf("ordinary read produced %d alerts", len(got))
	}
	primeBurst()
	if body := read(); body != normalBody {
		t.Fatalf("alert changed the read response: %s", body)
	}
	read()
	deadline := time.Now().Add(5 * time.Second)
	for {
		broadcaster.mu.Lock()
		count := len(broadcaster.userCalls)
		broadcaster.mu.Unlock()
		if count >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	assertRefresh := func(want int) {
		t.Helper()
		broadcaster.mu.Lock()
		defer broadcaster.mu.Unlock()
		recipients := make(map[string]int)
		for _, delivery := range broadcaster.userCalls {
			var frame struct {
				Type    string         `json:"type"`
				Payload map[string]any `json:"payload"`
			}
			if err := json.Unmarshal(delivery.msg, &frame); err != nil {
				t.Fatal(err)
			}
			if frame.Type == protocol.EventInboxNew {
				t.Error("alert content must not be sent on the inbox event bus")
			}
			if frame.Type != protocol.EventInboxBatchRead {
				continue
			}
			recipients[delivery.userID]++
			if len(frame.Payload) != 2 || frame.Payload["count"] != float64(0) ||
				frame.Payload["recipient_id"] != delivery.userID {
				t.Errorf("refresh carries unexpected data: %s", delivery.msg)
			}
		}
		if len(recipients) != want || want == 2 && (recipients[firstOwnerID] != 1 || recipients[secondOwnerID] != 1) {
			t.Errorf("refresh recipients = %v, want %d owners", recipients, want)
		}
	}
	assertRefresh(2)
	alertID := ""
	for _, token := range []string{firstOwner, secondOwner} {
		got := alerts(token, "/api/inbox?fresh=1")
		if len(got) != 1 {
			t.Fatalf("owner got %d alerts, want one", len(got))
		}
		report, ok := inbox.ParseReadVolumeReport(got[0].Details)
		if !ok || report.Reads != 3 || report.Rule != "hard_limit" || report.ViewerIsReader || report.ReaderName != readerName ||
			len(report.Routes) != 1 || report.Routes[0].Template != "GET /api/issues" || report.Routes[0].Reads != 3 {
			t.Fatalf("unexpected report: %+v", report)
		}
		if got[0].Body == nil {
			t.Fatal("notice body is missing")
		}
		detail, hasIdentity := strings.CutPrefix(*got[0].Body, readerName+" ("+readerEmail+") ")
		var bytes int
		if n, _ := fmt.Sscanf(detail, "read %d bytes", &bytes); !hasIdentity || n != 1 ||
			bytes < len(normalBody) || bytes >= 200<<20 || !strings.Contains(detail, "session_bearer") {
			t.Fatalf("wrong reader, workspace volume, or credential: %s", *got[0].Body)
		}
		if token == firstOwner {
			alertID = got[0].ID
		}
		for _, excluded := range []string{readerSession, adminSession} {
			if got := alerts(excluded, "/api/inbox?fresh=1"); len(got) != 0 {
				t.Fatalf("non-owner listed %d alerts", len(got))
			}
			// Rows are returned by the read-state endpoint, the real
			// individual-item lookup available to inbox clients.
			rec := call(http.MethodPost, "/api/inbox/"+got[0].ID+"/read", excluded, f.WorkspaceID)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("non-owner item lookup status = %d: %s", rec.Code, rec.Body)
			}
		}
	}
	for _, request := range []struct{ method, path string }{
		{http.MethodGet, "/api/inbox?fresh=1"}, {http.MethodGet, "/api/inbox/unread-count"},
		{http.MethodGet, "/api/inbox/unread-summary"}, {http.MethodPost, "/api/inbox/mark-all-read"},
		{http.MethodPost, "/api/inbox/archive-all"},
	} {
		body := requireOK(call(request.method, request.path, taskToken, f.WorkspaceID))
		if body != "[]\n" && body != "{\"count\":0}\n" {
			t.Fatalf("owner-triggered agent saw or changed its owner's alert at %s: %s", request.path, body)
		}
	}
	if rec := call(http.MethodPost, "/api/inbox/"+alertID+"/read", taskToken, f.WorkspaceID); rec.Code != http.StatusNotFound {
		t.Fatalf("owner-triggered agent item lookup status = %d: %s", rec.Code, rec.Body)
	}
	requireOK(call(http.MethodPost, "/api/inbox/"+alertID+"/archive", firstOwner, f.WorkspaceID))
	if got := alerts(firstOwner, "/api/inbox/archived"); len(got) != 1 {
		t.Fatalf("owner archived alerts = %d, want 1", len(got))
	}
	for _, path := range []string{"/api/inbox/archived", "/api/inbox/archived/page?group_id=" + alertID, "/api/inbox/archived/facets"} {
		body := requireOK(call(http.MethodGet, path, taskToken, f.WorkspaceID))
		if strings.Contains(body, alertID) || strings.Contains(body, "read_volume_alert") || strings.Contains(body, "\"system\":1") {
			t.Fatalf("agent saw archived alert at %s: %s", path, body)
		}
	}
	f.Exec(t, `UPDATE member SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2`, f.WorkspaceID, secondOwnerID)
	if got := alerts(secondOwner, "/api/inbox?fresh=1"); len(got) != 0 {
		t.Fatalf("former owner saw %d alerts", len(got))
	}

	countAlerts := func(workspace string) int {
		t.Helper()
		return f.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id = $1 AND type = 'read_volume_alert'`, workspace)
	}
	if got := countAlerts(otherWorkspace); got != 0 {
		t.Fatalf("other workspace received %d alerts", got)
	}
	primeBurst()
	// This endpoint is account-scoped, even with a valid workspace selector.
	requireOK(call(http.MethodGet, "/api/me", readerSession, f.WorkspaceID))
	if got, err := rdb.HGet(t.Context(), key, "alerted").Int(); got != 1 || err != nil {
		t.Fatalf("account-scoped read did not cross the threshold: %d, %v", got, err)
	}
	notifyReadVolumeOwners(db.New(testPool), bus)(t.Context(), middleware.ReadVolumeAlert{
		WorkspaceID: f.WorkspaceID, UserID: otherOwner, Credential: middleware.CredentialPAT, Bytes: 1,
	})
	if got := countAlerts(f.WorkspaceID); got != 2 {
		t.Fatalf("unscoped or nonmember read created an alert, workspace count = %d", got)
	}

	// Only reject this fixture's alert inserts. Other tests may use the same DB.
	reject := "reject_read_notice_" + strings.ReplaceAll(f.WorkspaceID, "-", "")
	if err := dbfx.ExecDDL(t.Context(), testPool, `
		CREATE FUNCTION `+reject+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture inbox write rejected'; END $$;
		CREATE TRIGGER `+reject+` BEFORE INSERT ON inbox_item FOR EACH ROW
		WHEN (NEW.workspace_id = '`+f.WorkspaceID+`'::uuid AND NEW.type = 'read_volume_alert')
		EXECUTE FUNCTION `+reject+`();
	`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dbfx.ExecDDL(context.Background(), testPool, `DROP TRIGGER `+reject+` ON inbox_item; DROP FUNCTION `+reject+`();`); err != nil {
			t.Error(err)
		}
	})
	primeBurst()
	if body := read(); body != normalBody {
		t.Fatalf("inbox write failure changed the read: %s", body)
	}
	if got, err := rdb.HGet(t.Context(), key, "alerted").Int(); got != 1 || err != nil {
		t.Fatalf("failed-write read did not cross the threshold: %d, %v", got, err)
	}
	if got := countAlerts(f.WorkspaceID); got != 2 {
		t.Fatalf("failed write created an alert, workspace count = %d", got)
	}
	assertRefresh(2)
}

func TestReadVolumeRunInboxProjection(t *testing.T) {
	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	f.WorkspaceID = f.Workspace(t, "Read run", "read-run-"+uuid.NewString())
	f.Cleanup(t, `DELETE FROM inbox_item WHERE workspace_id = $1`, f.WorkspaceID)
	reader := f.User(t, "Reader", "read-run-"+uuid.NewString()+"@example.test")
	other := f.User(t, "Other owner", "read-run-"+uuid.NewString()+"@example.test")
	f.Member(t, f.WorkspaceID, reader, "owner")
	f.Member(t, f.WorkspaceID, other, "owner")
	f.UserID = reader
	project := f.Project(t, "Private run", dbfx.Cols{"visibility": "private"})
	f.InsertNoID(t, "project_member", dbfx.Cols{
		"workspace_id": f.WorkspaceID, "project_id": project, "user_id": reader,
	}, "project_id = $1 AND user_id = $2", project, reader)
	issue := f.Issue(t, "Visible only to the reader", dbfx.Cols{"project_id": project})
	runtime := f.Runtime(t, "Read runtime")
	agent := f.Agent(t, "Read agent", runtime)
	privateRun := f.Task(t, agent, dbfx.Cols{"runtime_id": runtime, "issue_id": issue})
	chat := f.ChatSession(t, agent)
	noIssueRun := f.Task(t, agent, dbfx.Cols{"runtime_id": runtime, "chat_session_id": chat})
	bus := events.New()
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), bus, analytics.NoopClient{}, nil, RouterOptions{})
	notify := notifyReadVolumeOwners(db.New(testPool), bus)
	for _, task := range []string{privateRun, noIssueRun} {
		notify(t.Context(), middleware.ReadVolumeAlert{
			WorkspaceID: f.WorkspaceID, UserID: reader, TaskID: task,
			Credential: middleware.CredentialTaskToken, Reads: 1, Bytes: 300,
			Rule: "hard_limit", WindowStart: time.Now().UTC().Truncate(5 * time.Minute), AlertTime: time.Now().UTC(),
		})
	}
	for _, viewer := range []string{reader, other} {
		token, err := generateTestJWT(viewer, "", "owner")
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/inbox?fresh=1", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Workspace-ID", f.WorkspaceID)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var items []handler.InboxItemResponse
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &items) != nil || len(items) != 2 {
			t.Fatalf("expected two alerts, got %d: %s", rec.Code, rec.Body)
		}
		var visibleRun, unlinkedRun bool
		for _, item := range items {
			report, ok := inbox.ParseReadVolumeReport(item.Details)
			if !ok || report.ViewerIsReader != (viewer == reader) {
				t.Fatalf("wrong report identity: %+v", report)
			}
			if report.TaskID == privateRun && report.IssueKey != "" {
				visibleRun = true
			}
			if report.TaskID == noIssueRun && report.IssueKey == "" {
				unlinkedRun = true
			}
		}
		if visibleRun != (viewer == reader) || unlinkedRun != (viewer == reader) {
			t.Fatalf("wrong run projection: reader=%t, private=%t, unlinked=%t", viewer == reader, visibleRun, unlinkedRun)
		}
		if viewer == other && (strings.Contains(rec.Body.String(), privateRun) || strings.Contains(rec.Body.String(), noIssueRun) || strings.Contains(rec.Body.String(), issue)) {
			t.Fatal("response leaks the private run or issue ID")
		}
	}
}
