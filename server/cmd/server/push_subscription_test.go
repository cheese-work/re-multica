package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/auth"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
)

const pushPath = "/api/push/subscriptions"

func enablePush(t *testing.T) {
	t.Setenv("MULTICA_VAPID_PUBLIC_KEY", "test-public")
	t.Setenv("MULTICA_VAPID_PRIVATE_KEY", "test-private")
	t.Setenv("MULTICA_VAPID_SUBJECT", "mailto:test@example.test")
}

// pushUser creates a second person with a browser session of their own.
func pushUser(t *testing.T) (userID, token string) {
	t.Helper()
	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	email := "push-" + uuid.NewString() + "@example.test"
	userID = f.User(t, "Push user", email)
	f.Cleanup(t, `DELETE FROM push_subscription WHERE user_id = $1`, userID)
	return userID, pushSession(t, userID)
}

func pushSession(t *testing.T, userID string) string {
	t.Helper()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": userID, "sid": uuid.NewString(),
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
	}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func pushCall(t *testing.T, token, method, path string, body any) (int, string) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(method, testServer.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

func browserSubscription(endpoint string) map[string]any {
	key := func(n int) string { return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{4}, n)) }
	return map[string]any{"endpoint": endpoint, "keys": map[string]string{"p256dh": key(65), "auth": key(16)}}
}

func pushEndpoint() string { return "https://fcm.googleapis.com/fcm/send/" + uuid.NewString() }

func pushRows(t *testing.T, endpoint string) (n int) {
	t.Helper()
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM push_subscription WHERE endpoint = $1`, endpoint).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPushSubscriptionIsOwnedAndIdempotent(t *testing.T) {
	enablePush(t)
	_, alice := pushUser(t)
	_, bob := pushUser(t)
	endpoint := pushEndpoint()

	code, first := pushCall(t, alice, "POST", pushPath, browserSubscription(endpoint))
	if code != http.StatusOK {
		t.Fatalf("subscribe: %d %s", code, first)
	}
	if code, again := pushCall(t, alice, "POST", pushPath, browserSubscription(endpoint)); code != http.StatusOK || again != first {
		t.Fatalf("duplicate subscribe: %d %s, want the same id as %s", code, again, first)
	}
	if n := pushRows(t, endpoint); n != 1 {
		t.Fatalf("rows after duplicate subscribe = %d", n)
	}

	if _, list := pushCall(t, alice, "GET", pushPath, nil); !strings.Contains(list, endpoint) {
		t.Fatalf("owner list is missing the subscription: %s", list)
	}
	if code, list := pushCall(t, bob, "GET", pushPath, nil); code != http.StatusOK || strings.Contains(list, endpoint) {
		t.Fatalf("another user can read it: %d %s", code, list)
	}
	if code, body := pushCall(t, bob, "DELETE", pushPath, map[string]string{"endpoint": endpoint}); code != http.StatusNoContent {
		t.Fatalf("delete of a foreign endpoint: %d %s", code, body)
	}
	if n := pushRows(t, endpoint); n != 1 {
		t.Fatal("another user deleted the subscription")
	}

	// Knowing the endpoint alone does not take a device over; holding the
	// browser's keys too (the same browser, a new login) does.
	stolen := browserSubscription(endpoint)
	stolen["keys"] = map[string]string{
		"p256dh": base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{5}, 65)),
		"auth":   base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{5}, 16)),
	}
	if code, body := pushCall(t, bob, "POST", pushPath, stolen); code != http.StatusConflict {
		t.Fatalf("takeover without the browser keys: %d %s", code, body)
	}
	if code, body := pushCall(t, bob, "POST", pushPath, browserSubscription(endpoint)); code != http.StatusOK {
		t.Fatalf("same browser, new login: %d %s", code, body)
	}
	if _, list := pushCall(t, alice, "GET", pushPath, nil); strings.Contains(list, endpoint) {
		t.Fatal("the previous owner still sees the device")
	}

	if code, _ := pushCall(t, bob, "DELETE", pushPath, map[string]string{"endpoint": endpoint}); code != http.StatusNoContent {
		t.Fatalf("owner delete: %d", code)
	}
	if n := pushRows(t, endpoint); n != 0 {
		t.Fatal("owner delete left the row")
	}
}

// Subscriptions follow the person across workspaces, so a credential scoped to
// one workspace (an agent's task token) must not reach them.
func TestPushSubscriptionRefusesAgentCredentials(t *testing.T) {
	enablePush(t)
	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	runtimeID := f.Runtime(t, "Push runtime "+uuid.NewString())
	agentID := f.Agent(t, "Push agent "+uuid.NewString(), runtimeID)
	token := mintInboxTaskToken(t, f, f.Task(t, agentID, dbfx.Cols{"runtime_id": runtimeID, "status": "running"}), agentID)
	for _, method := range []string{"GET", "POST", "DELETE"} {
		if code, body := pushCall(t, token, method, pushPath, browserSubscription(pushEndpoint())); code != http.StatusForbidden {
			t.Fatalf("%s with a task token: %d %s", method, code, body)
		}
	}
}

func TestPushSubscriptionRefusesUnsafeInput(t *testing.T) {
	enablePush(t)
	_, alice := pushUser(t)
	for _, endpoint := range []string{
		"http://fcm.googleapis.com/x", "https://127.0.0.1/x", "https://[::1]/x", "https://localhost./x",
		"https://127.1/x", "https://metadata.google.internal/x", "https://db.internal/x",
		"https://evil.example.com/x", "https://fcm.googleapis.com.evil.example/x",
		"https://user@fcm.googleapis.com/x", "https://fcm.googleapis.com:8080/x",
		"https://fcm.googleapis.com/" + strings.Repeat("a", 2100),
		// An IPv6 zone ends in an allowed suffix but dials the address before it.
		"https://[::ffff:127.0.0.1%25.push.apple.com]/x",
		"https://[::ffff:169.254.169.254%25.push.apple.com]/x",
		"https://[fd00::1%25.notify.windows.com]/x",
	} {
		if code, body := pushCall(t, alice, "POST", pushPath, browserSubscription(endpoint)); code != http.StatusBadRequest {
			t.Errorf("%.80s: %d %s", endpoint, code, body)
		}
	}
	for _, endpoint := range []string{
		"https://updates.push.services.mozilla.com/wpush/v2/" + uuid.NewString(),
		"https://web.push.apple.com/" + uuid.NewString(),
		"https://wns2-par02p.notify.windows.com/w/?token=" + uuid.NewString(),
	} {
		if code, body := pushCall(t, alice, "POST", pushPath, browserSubscription(endpoint)); code != http.StatusOK {
			t.Errorf("%s: %d %s", endpoint, code, body)
		}
	}
	bad := browserSubscription(pushEndpoint())
	bad["keys"] = map[string]string{"p256dh": "short", "auth": "short"}
	if code, _ := pushCall(t, alice, "POST", pushPath, bad); code != http.StatusBadRequest {
		t.Errorf("bad keys accepted: %d", code)
	}
	if code, body := pushCall(t, alice, "DELETE", pushPath, map[string]string{"endpoint": "https://fcm.googleapis.com/\x00"}); code != http.StatusBadRequest {
		t.Errorf("delete with a NUL: %d %s", code, body)
	}
}

func TestPushSubscriptionIsInertWithoutKeys(t *testing.T) {
	t.Setenv("MULTICA_VAPID_PUBLIC_KEY", "")
	t.Setenv("MULTICA_VAPID_PRIVATE_KEY", "")
	t.Setenv("MULTICA_VAPID_SUBJECT", "")
	_, alice := pushUser(t)
	endpoint := pushEndpoint()
	if code, body := pushCall(t, alice, "POST", pushPath, browserSubscription(endpoint)); code != http.StatusServiceUnavailable {
		t.Fatalf("subscribe without keys: %d %s", code, body)
	}
	if n := pushRows(t, endpoint); n != 0 {
		t.Fatal("a row was stored without keys")
	}
	if _, body := pushCall(t, alice, "GET", "/api/push/config", nil); strings.TrimSpace(body) != `{"enabled":false,"public_key":""}` {
		t.Fatalf("config = %s", body)
	}
}

// Logout removes the devices this login registered, and only those. It works
// even after the keys are removed again.
func TestLogoutDropsOnlyThatSessionsPushSubscriptions(t *testing.T) {
	enablePush(t)
	aliceID, laptop := pushUser(t)
	phone := pushSession(t, aliceID)
	onLaptop, onPhone := pushEndpoint(), pushEndpoint()
	for token, endpoint := range map[string]string{laptop: onLaptop, phone: onPhone} {
		if code, body := pushCall(t, token, "POST", pushPath, browserSubscription(endpoint)); code != http.StatusOK {
			t.Fatalf("subscribe: %d %s", code, body)
		}
	}
	t.Setenv("MULTICA_VAPID_PRIVATE_KEY", "")
	if code, body := pushCall(t, laptop, "POST", "/auth/logout", nil); code != http.StatusOK {
		t.Fatalf("logout: %d %s", code, body)
	}
	if pushRows(t, onLaptop) != 0 || pushRows(t, onPhone) != 1 {
		t.Fatalf("after logout: laptop=%d phone=%d", pushRows(t, onLaptop), pushRows(t, onPhone))
	}
}

// Devices follow the person across workspaces, so only their own sign-in may
// reach them: a token (which may be bound to one workspace) may not.
func TestPushSubscriptionNeedsALoginSession(t *testing.T) {
	enablePush(t)
	userID, _ := pushUser(t)
	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	pat := "mul_" + uuid.NewString()
	f.Insert(t, "personal_access_token", dbfx.Cols{
		"user_id": userID, "name": "push", "token_hash": auth.HashToken(pat), "token_prefix": pat[:12],
	})
	for _, method := range []string{"GET", "POST", "DELETE"} {
		if code, body := pushCall(t, pat, method, pushPath, browserSubscription(pushEndpoint())); code != http.StatusForbidden {
			t.Errorf("%s with a personal access token: %d %s", method, code, body)
		}
	}

	// A sign-in token without a `sid` could never be cleaned up at logout.
	noSID, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": userID, "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}
	if code, body := pushCall(t, noSID, "POST", pushPath, browserSubscription(pushEndpoint())); code != http.StatusBadRequest {
		t.Errorf("subscribe without a sid: %d %s", code, body)
	}
}

func TestPushConfigNeverReturnsThePrivateKey(t *testing.T) {
	enablePush(t)
	_, alice := pushUser(t)
	code, body := pushCall(t, alice, "GET", "/api/push/config", nil)
	if code != http.StatusOK || strings.TrimSpace(body) != `{"enabled":true,"public_key":"test-public"}` {
		t.Fatalf("config = %d %s", code, body)
	}
}

// The web client authenticates by cookie.
func TestCookieLogoutDropsPushSubscriptions(t *testing.T) {
	enablePush(t)
	_, session := pushUser(t)
	endpoint := pushEndpoint()
	if code, body := pushCall(t, session, "POST", pushPath, browserSubscription(endpoint)); code != http.StatusOK {
		t.Fatalf("subscribe: %d %s", code, body)
	}
	req, err := http.NewRequest("POST", testServer.URL+"/auth/logout", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: auth.AuthCookieName, Value: session})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || pushRows(t, endpoint) != 0 {
		t.Fatalf("cookie logout: %d, rows=%d", resp.StatusCode, pushRows(t, endpoint))
	}
}
