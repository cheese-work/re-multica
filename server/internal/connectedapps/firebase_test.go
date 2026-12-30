package connectedapps

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

const firebaseTestWorkspace = "00000000-0000-0000-0000-000000000001"

func firebaseTestEnv() map[string]string {
	return map[string]string{
		"MULTICA_FIREBASE_WORKSPACE_ID":         firebaseTestWorkspace,
		"MULTICA_FIREBASE_ANDROID_APP_ID":       "1:123:android:abc",
		"MULTICA_FIREBASE_SERVICE_ACCOUNT_JSON": `{"type":"service_account","client_email":"connector@example.test","private_key":"test-key"}`,
	}
}

func TestFirebaseConnectorRegistration(t *testing.T) {
	env := firebaseTestEnv()
	configured := ConnectorsFromEnv(func(key string) string { return env[key] })
	if len(configured) != 1 || configured[0].Slug != "firebase-crashlytics" ||
		!configured[0].RunReadable || configured[0].WorkspaceID != firebaseTestWorkspace {
		t.Fatal("expected the configured Firebase Crashlytics connector for one workspace")
	}
	for key := range env {
		if connectors := ConnectorsFromEnv(func(name string) string {
			if name == key {
				return ""
			}
			return env[name]
		}); len(connectors) != 0 {
			t.Errorf("connector enabled without %s", key)
		}
	}
}

func firebaseTestAnswer(p string, query url.Values) string {
	const app = "/projects/123/apps/1:123:android:abc"
	switch p {
	case "/v1beta1/projects/123/androidApps/1:123:android:abc":
		return `{"appId":"1:123:android:abc","packageName":"com.example.app","displayName":"private-value"}`
	case "/v1alpha" + app + "/reports/topIssues":
		if query.Get("page_size") == "1" && query.Get("filter.issue.error_types") == "ANR" {
			return `{"groups":[{"issue":{"id":"anr1","errorType":"ANR","title":"private-value Input dispatching timed out"},"metrics":[{"eventsCount":"43"}]}]}`
		}
		if query.Get("page_size") == "10" {
			return `{"groups":[{"issue":{"id":"crash1","errorType":"FATAL"},"metrics":[{"eventsCount":"21"}]}]}`
		}
	case "/v1alpha" + app + "/events":
		if query.Get("page_size") != "3" || !strings.Contains(query.Get("fields"), "threads(") {
			return ""
		}
		switch query.Get("filter.issue.id") {
		case "anr1":
			return `{"events":[{"issue":{"errorType":"ANR"},"exceptions":[{"frames":[{"symbol":"noThread"}]}]},{
				"eventTime":"2026-12-29T02:03:04Z","issue":{"errorType":"ANR"},"device":{"displayName":"Samsung (A12)"},
				"user":{"id":"private-value"},"installationUuid":"private-value","sessionId":"private-value",
				"customKeys":{"key":"private-value"},"logs":[{"message":"private-value"}],"breadcrumbs":[{"title":"private-value"}],
				"exceptions":[{"exceptionMessage":"private-value c2dm.intent.RECEIVE","frames":[{"symbol":"example.Exception"}]}],
				"threads":[{"name":"main (private-value)","crashed":true,"frames":[{"symbol":"android.os.MessageQueue.nativePollOnce","file":"MessageQueue.java","line":"9"}]},
				{"name":"private-value","blamed":true,"frames":[{"symbol":"worker.at user@example.test","file":"/private-value/Worker.kt","line":"3"}]},
				{"name":"private-value","frames":[]}] }]}`
		case "crash1":
			return `{"events":[{"issue":{"errorType":"FATAL"},"exceptions":[{"frames":[{"symbol":"example.Crash"}]}]}]}`
		case "empty":
			return `{}`
		case "no-stack":
			return `{"events":[{"threads":[{"name":"main"}]}]}`
		case "oversized":
			return fmt.Sprintf(`{"events":[{"threads":[{"name":"main","frames":[{"symbol":%q}]}]}]}`, strings.Repeat("a", maxResultBytes))
		}
	}
	return ""
}

const firebaseTestToken = "ya29.fake-access-token"

type firebaseRoundTripper func(*http.Request) (*http.Response, error)

func (r firebaseRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return r(req) }

func firebaseTestTransport(t *testing.T, connector *Connector, rawURL string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "connector@example.test",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		"token_uri":   "https://untrusted.example.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	client := *connectorHTTP
	client.Transport = firebaseRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == "https://oauth2.googleapis.com/token" {
			if req.Method != http.MethodPost || req.ParseForm() != nil || req.PostForm.Get("assertion") == "" {
				t.Error("expected service account token exchange")
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"access_token":"` + firebaseTestToken + `","token_type":"Bearer","expires_in":3600}`))}, nil
		}
		wantHost := "firebasecrashlytics.googleapis.com"
		if strings.HasPrefix(req.URL.Path, "/v1beta1/") {
			wantHost = "firebase.googleapis.com"
		}
		if req.URL.Host != wantHost || req.Header.Get("Authorization") != "Bearer "+firebaseTestToken {
			t.Error("unexpected Firebase host or missing server credential")
		}
		req = req.Clone(req.Context())
		req.URL.Scheme, req.URL.Host = endpoint.Scheme, endpoint.Host
		return http.DefaultTransport.RoundTrip(req)
	})
	connector.client = firebaseServiceClient(string(raw), &client)
}

func TestFirebaseConnectorReadStack(t *testing.T) {
	c, upstream, _ := registeredConnectors(t, firebaseConnector)
	gateway := connectorUpstream{connectors: map[string]*Connector{c.Slug: &c}, now: func() time.Time { return contractNow }}
	call := func(name string, args map[string]any) (string, error) {
		t.Helper()
		out, err := gateway.CallTool(t.Context(), c.Slug, "", name, args)
		return string(out), err
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
		want []string
	}{
		{"get_android_app", nil, []string{"com.example.app"}},
		{"list_crashlytics_issues", nil, []string{"crash1", "FATAL", "21"}},
		{"get_crashlytics_stack", nil, []string{"anr1", "Thread main (crashed)", "Thread thread-2 (blamed)", "Thread thread-3", "Samsung (A12)", "nativePollOnce", "FCM-RECEIVER", "Worker.kt:3"}},
		{"get_crashlytics_stack", map[string]any{"issue_id": "crash1"}, []string{"example.Crash"}},
		{"get_crashlytics_stack", map[string]any{"issue_id": "empty"}, []string{`"rows":[]`}},
	} {
		got, err := call(tc.tool, tc.args)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s omitted %q", tc.tool, want)
			}
		}
		for _, secret := range []string{"private-value", "user@example.test", firebaseTestToken, "noThread"} {
			if strings.Contains(got, secret) {
				t.Errorf("%s included a filtered field", tc.tool)
			}
		}
	}
	for _, issue := range []string{"no-stack", "oversized", "bad&filter.issue.id=anr1"} {
		if _, err := call("get_crashlytics_stack", map[string]any{"issue_id": issue}); err == nil {
			t.Errorf("get_crashlytics_stack accepted %q", issue)
		}
	}
	if _, err := call("close_crashlytics_issue", map[string]any{"issue_id": "anr1"}); err == nil {
		t.Error("unregistered write was accepted")
	}
	if len(upstream.writes) != 0 {
		t.Fatal("Firebase received a write")
	}
}
