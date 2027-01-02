package handler

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestLoadBrowserPush(t *testing.T) {
	private, public, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	rawPublic, err := base64.RawURLEncoding.DecodeString(public)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(rawPublic)
	fingerprint := fmt.Sprintf("%x", digest[:8])
	const contact = "admin@example.org"

	dir := t.TempDir()
	write := func(name, value string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	keyFile := write("key", private+"\n")
	contactFile := write("contact", contact+"\r\n")
	empty := write("empty", "")
	const invalid = "invalid-secret-marker"
	bad := write("invalid", invalid)
	missing := filepath.Join(dir, "missing")
	for _, tc := range []struct {
		name, key, contact, keyFile, contactFile string
		enabled, warn                            bool
	}{
		{name: "unconfigured"},
		{name: "files", keyFile: keyFile, contactFile: contactFile, enabled: true},
		{name: "direct only", key: private, contact: contact, enabled: true},
		{name: "direct wins", key: private, contact: contact, keyFile: missing, contactFile: bad, enabled: true},
		{name: "mixed", key: private, keyFile: missing, contactFile: contactFile, enabled: true},
		{name: "invalid direct wins", key: invalid, keyFile: keyFile, contactFile: contactFile, warn: true},
		{name: "one path unset", keyFile: keyFile, warn: true},
		{name: "missing", keyFile: missing, contactFile: missing, warn: true},
		{name: "unreadable", keyFile: keyFile, contactFile: dir, warn: true},
		{name: "empty key", keyFile: empty, contactFile: contactFile, warn: true},
		{name: "empty contact", keyFile: keyFile, contactFile: empty, warn: true},
		{name: "invalid key", keyFile: bad, contactFile: contactFile, warn: true},
		{name: "invalid contact", keyFile: keyFile, contactFile: bad, warn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WEB_PUSH_PRIVATE_KEY", tc.key)
			t.Setenv("WEB_PUSH_CONTACT", tc.contact)
			t.Setenv("WEB_PUSH_PRIVATE_KEY_FILE", tc.keyFile)
			t.Setenv("WEB_PUSH_CONTACT_FILE", tc.contactFile)
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			cfg := loadBrowserPush()
			if (cfg != nil) != tc.enabled {
				t.Fatalf("push enabled = %t, want %t", cfg != nil, tc.enabled)
			}
			if cfg != nil && (cfg.private != private || cfg.public != public || cfg.contact != contact) {
				t.Fatal("incorrect push settings")
			}
			log := logs.String()
			if strings.Contains(log, private) || strings.Contains(log, contact) || strings.Contains(log, invalid) || strings.Contains(log, dir) {
				t.Fatal("push startup log leaked configuration")
			}
			if tc.warn {
				if strings.Count(log, "\n") != 1 || !strings.Contains(log, "level=WARN msg=\"browser push disabled") {
					t.Fatal("expected one warning")
				}
			} else if tc.enabled {
				if strings.Count(log, "\n") != 1 || !strings.Contains(log, "public_key_fingerprint="+fingerprint) {
					t.Fatal("expected one log with the public key fingerprint")
				}
			} else if log != "" {
				t.Fatal("expected no logs for unconfigured push")
			}
		})
	}
}

func TestBrowserPushDestination(t *testing.T) {
	for _, raw := range []string{
		"https://web.push.apple.com/device",
		"https://WEB.PUSH.APPLE.COM:443/device",
		"https://updates.push.services.mozilla.com/wpush/v2/device",
		"https://fcm.googleapis.com/fcm/send/device",
		"https://fcm.googleapis.com/wp/device",
		"https://wns2-example.notify.windows.com/w/?token=device",
		"https://cloud.notify.windows.com:443/?token=device",
	} {
		if !pushEndpointAllowed(raw) {
			t.Errorf("rejected %s", raw)
		}
	}
	for _, raw := range []string{
		"https://example.org/wp/device",
		"http://web.push.apple.com/device",
		"https://web.push.apple.com:80/device",
		"https://fcm.googleapis.com@localhost/wp/device",
		"https://fcm.googleapis.com/other",
		"https://web.push.apple.com.example.org/device",
		"https://fake-notify.windows.com/device",
		"https://edge.notify.windows.com.example.org/device",
		"https://edge.notify.windows.com@other.example.org/device",
		"https://notify.windows.com/device",
		"https://.notify.windows.com/device",
		"https://..notify.windows.com/device",
		"https://edge..notify.windows.com/device",
		"https://a..b.notify.windows.com/device",
		"https://edge.notify.windows.com:8443/device",
		"http://edge.notify.windows.com/device",
		"https://edge.notify.windows.com/",
	} {
		if pushEndpointAllowed(raw) {
			t.Errorf("accepted %s", raw)
		}
	}
}

type pushClient func(*http.Request) (*http.Response, error)

func (f pushClient) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestBrowserPushExpiryPlan(t *testing.T) {
	ctx := t.Context()
	tx, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// A tiny fixture can favor a sequential scan even with a usable index.
	if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
		t.Fatal(err)
	}
	query := generatedQueries(t, filepath.Join("..", "..", "pkg", "db", "generated", "browser_push.sql.go"))["DeleteExpiredBrowserPush"]
	var plan string
	if err := tx.QueryRow(ctx, "EXPLAIN (COSTS OFF, FORMAT JSON) "+query).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plan, "Seq Scan") || !strings.Contains(plan, "idx_browser_push_expires") {
		t.Fatalf("cleanup must seek expired subscriptions: %s", plan)
	}
}

func TestBrowserPushDeliveryAccess(t *testing.T) {
	ws := testWorkspaceID
	user := dbfx.User(t, "Push recipient", randomID()+"@example.test")
	member := dbfx.Member(t, ws, user, "member")
	project := dbfx.Project(t, "Private", testutil.Cols{"visibility": "private"})
	issue := dbfx.Issue(t, "Private issue", testutil.Cols{"project_id": project})
	question := dbfx.Comment(t, issue, "Private question", testutil.Cols{"question": `{}`})
	id := dbfx.Insert(t, "inbox_item", testutil.Cols{
		"workspace_id": ws, "recipient_type": "member", "recipient_id": user,
		"type": "agent_question", "title": "Alert", "issue_id": issue,
		"details": `{"comment_id":"` + question + `"}`,
	})
	private := browserAlert{workspace: ws, user: user, id: id}

	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "https://web.push.apple.com/" + randomID()
	dbfx.InsertNoID(t, "browser_push", testutil.Cols{
		"endpoint": endpoint, "user_id": user, "login_id": randomID(), "application_key": pub,
		"p256dh": key, "auth_secret": "AAAAAAAAAAAAAAAAAAAAAA", "expires_at": time.Now().Add(time.Hour),
	}, "endpoint = $1", endpoint)
	calls := 0
	h := &Handler{Queries: testHandler.Queries, browserPush: &browserPushConfig{
		private: priv, public: pub, contact: "admin@example.org",
		client: pushClient(func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
		}),
	}}
	check := func(name string, alert browserAlert, want int) {
		t.Helper()
		calls = 0
		h.deliverBrowserAlert(t.Context(), alert)
		if calls != want {
			t.Errorf("%s: got %d deliveries, want %d", name, calls, want)
		}
	}
	check("nonparticipant private issue", private, 0)
	// Reuse the same queued alerts and subscription after a role change.
	dbfx.Exec(t, "UPDATE member SET role = 'guest' WHERE id = $1", member)
	check("guest outside project", private, 0)
	dbfx.InsertNoID(t, "project_member", testutil.Cols{
		"workspace_id": ws, "project_id": project, "user_id": user,
	}, "project_id = $1 AND user_id = $2", project, user)
	check("guest in project", private, 1)
}

func TestBrowserPushSessionDelivery(t *testing.T) {
	if testHandler == nil {
		t.Skip("database unavailable")
	}
	ctx := t.Context()
	tx, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEB_PUSH_PRIVATE_KEY", priv)
	t.Setenv("WEB_PUSH_CONTACT", "admin@example.org")
	cfg := loadBrowserPush()
	if cfg == nil || cfg.public != pub {
		t.Fatal("configuration")
	}
	h := &Handler{Queries: q, browserPush: cfg}
	uid, ws := parseUUID(testUserID), parseUUID(testWorkspaceID)
	user, err := q.GetUser(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	login := func() string {
		cookie, err := h.issueJWT(user, auth.SessionClientLogin)
		if err != nil {
			t.Fatal(err)
		}
		return cookie
	}
	token, other := login(), login()
	_, deviceKey, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	sub := webpush.Subscription{Endpoint: "https://web.push.apple.com/" + randomID(), Keys: webpush.Keys{Auth: "AAAAAAAAAAAAAAAAAAAAAA", P256dh: deviceKey}}
	call := func(cookie, action, tab string) bool {
		t.Helper()
		req := newRequest("POST", "/api/me/browser-push", browserPushRequest{UserID: testUserID, Subscription: sub, ApplicationKey: pub, Tab: tab, Action: action})
		req.AddCookie(&http.Cookie{Name: auth.AuthCookieName, Value: cookie})
		w := httptest.NewRecorder()
		h.BrowserPush(w, req)
		var out struct {
			Active bool `json:"active"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s %d %s", action, w.Code, w.Body.String())
		}
		return out.Active
	}
	if call(token, "check", "") || !call(token, "subscribe", "") || !call(token, "subscribe", "") || call(other, "check", "") {
		t.Fatal("session binding")
	}
	call(other, "unsubscribe", "")
	if !call(token, "check", "") {
		t.Fatal("other session removed subscription")
	}
	pref := func(data string) {
		if _, err := q.UpsertNotificationPreference(ctx, db.UpsertNotificationPreferenceParams{UserID: uid, WorkspaceID: ws, Preferences: []byte(data)}); err != nil {
			t.Fatal(err)
		}
	}
	pref("{}")
	bus := events.New()
	var a browserAlert
	bus.Subscribe(protocol.EventInboxNew, func(e events.Event) { a, _ = browserAlertFor(e) })
	issue := dbfx.Issue(t, "Push issue")
	question := dbfx.Comment(t, issue, "Private question", testutil.Cols{"question": `{}`})
	_, added, err := inbox.Deliver(ctx, q, bus, inbox.Notification{Params: db.CreateInboxItemParams{
		WorkspaceID: ws, RecipientType: "member", RecipientID: uid, Type: "agent_question",
		IssueID: parseUUID(issue), Title: "private", Severity: "action_required", Details: []byte(`{"comment_id":"` + question + `"}`),
	}})
	if err != nil || !added || a.id == "" {
		t.Fatalf("inbox %v %v", added, err)
	}
	calls := 0
	cfg.client = pushClient(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != sub.Endpoint || r.Header.Get("Authorization") == "" || r.Header.Get("Content-Encoding") != "aes128gcm" {
			t.Error("invalid push request")
		}
		return &http.Response{StatusCode: 410, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	call(token, "focus", "one")
	call(token, "focus", "two")
	call(token, "blur", "one")
	h.deliverBrowserAlert(ctx, a)
	call(token, "blur", "two")
	pref(`{"system_notifications":"muted"}`)
	h.deliverBrowserAlert(ctx, a)
	if calls != 0 {
		t.Fatal("focus or mute ignored")
	}
	pref("{}")
	h.deliverBrowserAlert(ctx, a)
	if calls != 1 || call(token, "check", "") {
		t.Fatalf("deliver and remove expired endpoint, calls=%d", calls)
	}
	call(token, "subscribe", "")
	req := newRequest("POST", "/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: auth.AuthCookieName, Value: token})
	h.Logout(httptest.NewRecorder(), req)
	if call(token, "check", "") {
		t.Fatal("logout did not revoke")
	}
}

func TestBrowserPushRequestCards(t *testing.T) {
	ctx := t.Context()
	ws := parseUUID(testWorkspaceID)
	user := dbfx.User(t, "Push recipient", randomID()+"@example.test")
	dbfx.Member(t, testWorkspaceID, user, "member")
	uid := parseUUID(user)
	issue := parseUUID(dbfx.Issue(t, "Private issue title"))
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	endpoints := []string{"https://web.push.apple.com/" + randomID(), "https://fcm.googleapis.com/wp/" + randomID()}
	for i, endpoint := range endpoints {
		dbfx.InsertNoID(t, "browser_push", testutil.Cols{
			"endpoint": endpoint, "user_id": user, "login_id": randomID(), "application_key": pub,
			"p256dh": key, "auth_secret": "AAAAAAAAAAAAAAAAAAAAAA", "expires_at": time.Now().Add(time.Hour),
			"classic": i == 1,
		}, "endpoint = $1", endpoint)
	}
	var mu sync.Mutex
	calls := make(map[string]int)
	h := &Handler{Queries: testHandler.Queries, browserPush: &browserPushConfig{
		private: priv, public: pub, contact: "admin@example.org",
		client: pushClient(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			calls[r.URL.String()]++
			return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
		}),
	}}
	withFeatureFlag(t, h, featureflags.MulticaV1, true)
	publish := func(e events.Event) {
		if a, ok := browserAlertFor(e); ok {
			h.deliverBrowserAlert(ctx, a)
		}
	}
	bus := events.New()
	bus.SubscribeAll(publish)
	announce := func(kind, details string) db.InboxItem {
		t.Helper()
		item, added, err := inbox.Deliver(ctx, h.Queries, bus, inbox.Notification{
			Params: db.CreateInboxItemParams{
				WorkspaceID: ws, RecipientType: "member", RecipientID: uid, IssueID: issue,
				Type: kind, Severity: "action_required", Details: []byte(details), Title: "Private request",
			},
			IgnorePreferences: true,
		})
		if err != nil || !added {
			t.Fatalf("deliver %s: added=%v err=%v", kind, added, err)
		}
		return item
	}
	agent := dbfx.Agent(t, "Asking agent", "", testutil.Cols{"owner_id": user})
	session := dbfx.ChatSession(t, agent, testutil.Cols{"creator_id": user})
	publish(events.Event{Type: protocol.EventChatDone, WorkspaceID: testWorkspaceID, ChatSessionOwnerID: user, ChatSessionID: session,
		Payload: protocol.ChatDonePayload{Notification: &protocol.ChatReplyNotification{WorkspaceID: testWorkspaceID}, ChatSessionID: session, MessageID: randomID()}})
	publish(events.Event{Type: protocol.EventProjectChatActivity, WorkspaceID: testWorkspaceID, ChatSessionOwnerID: user, ChatSessionID: session,
		Payload: protocol.ProjectChatActivityPayload{WorkspaceID: testWorkspaceID, ChatSessionID: session, MessageID: randomID()}})
	announce("status_changed", `{"to":"cheese_decision"}`)
	announce("new_comment", `{"request_waiting":"true"}`)
	announce("app_action_reminder", `{"request_id":"`+randomID()+`"}`)
	if len(calls) != 0 {
		t.Errorf("updates and reminders generated push deliveries: %v", calls)
	}
	clear(calls)

	card := dbfx.Comment(t, uuidToString(issue), "Private question", testutil.Cols{"author_type": "agent", "author_id": agent, "question": `{}`})
	details := `{"comment_id":"` + card + `","request_waiting":"true"}`
	question := announce("agent_question", details)
	inbox.Announce(bus, question, nil)
	announce("agent_question", details) // Same card, different Inbox row.
	request := dbfx.Insert(t, "app_action_request", testutil.Cols{
		"workspace_id": ws, "issue_id": issue, "task_id": randomID(), "agent_id": agent,
		"approver_user_id": uid, "account_scope": "personal", "toolkit_slug": "test",
		"expires_at": time.Now().Add(time.Hour),
	})
	approval := announce("app_action_requested", `{"request_id":"`+request+`"}`)
	inbox.Announce(bus, approval, nil)

	issueRow, err := h.Queries.GetIssueInWorkspaceWithoutDescription(ctx, db.GetIssueInWorkspaceWithoutDescriptionParams{WorkspaceID: ws, ID: issue})
	if err != nil {
		t.Fatal(err)
	}
	root := fmt.Sprintf("/%s/issues/HAN-%d", handlerTestWorkspaceSlug, issueRow.Number)
	for _, tc := range []struct {
		item db.InboxItem
		card string
		path string
	}{
		{question, card, root + "#comment-" + card},
		{approval, request, root + "#app-request-" + request},
	} {
		msg, _, ok := h.browserCardMessage(ctx, tc.item, handlerTestWorkspaceSlug)
		if !ok || msg != (pushMessage{Tag: tc.card, Path: tc.path}) {
			t.Errorf("message for %s: got %+v, want card %s at %s", tc.item.Type, msg, tc.card, tc.path)
		}
	}
	for _, endpoint := range endpoints {
		if got := calls[endpoint]; got != 2 {
			t.Errorf("got %d deliveries to %s, want one per card", got, endpoint)
		}
	}
}
