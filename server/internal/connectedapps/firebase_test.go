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
	"regexp"
	"strings"
	"testing"
	"time"
)

const firebaseNoStackID = "00000000000000000000000000000001"

const firebaseEmptyID = "00000000000000000000000000000002"

const firebaseAnr1ID = "00000000000000000000000000000003"

const firebaseCrash1ID = "00000000000000000000000000000004"

const firebaseSharedID = "00000000000000000000000000000005"

const firebaseDistinctID = "00000000000000000000000000000006"

const firebaseWideID = "00000000000000000000000000000007"

const firebaseOversizedID = "00000000000000000000000000000008"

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
		if query.Get("filter.issue.error_types") == "ANR" {
			if query.Get("page_size") != "8" {
				return ""
			}
			return `{"groups":[{"issue":{"id":"` + firebaseNoStackID + `","errorType":"ANR"}},{"issue":{"id":"` + firebaseEmptyID + `","errorType":"ANR"}},{"issue":{"id":"` + firebaseAnr1ID + `","errorType":"ANR","title":"private-value Input dispatching timed out"},"metrics":[{"eventsCount":"43"}]}]}`
		}
		if query.Get("page_size") == "10" {
			return `{"groups":[{"issue":{"id":"` + firebaseCrash1ID + `","errorType":"FATAL"},"metrics":[{"eventsCount":"21"}]}]}`
		}
	case "/v1alpha" + app + "/events":
		if query.Get("page_size") != "3" || !strings.Contains(query.Get("fields"), "threads(") {
			return ""
		}
		switch query.Get("filter.issue.id") {
		case firebaseAnr1ID:
			return `{"events":[{"issue":{"errorType":"ANR"},"exceptions":[{"frames":[{"symbol":"noThread"}]}]},{
				"eventTime":"2026-12-29T02:03:04Z","issue":{"errorType":"ANR"},"operatingSystem":{"displayName":"Android (13)"},"version":{"displayVersion":"2.4.0","buildVersion":"102"},"processState":"background",
				"user":{"id":"private-value"},"installationUuid":"private-value","sessionId":"private-value",
				"customKeys":{"key":"private-value"},"logs":[{"message":"private-value"}],"breadcrumbs":[{"title":"private-value"}],
				"exceptions":[{"exceptionMessage":"private-value c2dm.intent.RECEIVE","frames":[{"symbol":"example.Exception"}]}],
				"threads":[{"name":"main (private-value)","crashed":true,"frames":[{"symbol":"android.os.MessageQueue.nativePollOnce","file":"MessageQueue.java","line":"9"}]},
				{"name":"private-value","blamed":true,"frames":[{"symbol":"worker.at user@example.test","file":"/private-value/Worker.kt","line":"3"}]},
				{"name":"private-value","frames":[]}] }]}`
		case firebaseCrash1ID:
			return `{"events":[{"issue":{"errorType":"FATAL"},"exceptions":[{"frames":[{"symbol":"example.Crash"}]}]}]}`
		case firebaseEmptyID:
			return `{}`
		case firebaseNoStackID:
			return `{"events":[{"threads":[{"name":"main"}]}]}`
		case firebaseSharedID:
			return largeFirebaseANR("shared")
		case firebaseDistinctID:
			return largeFirebaseANR("distinct")
		case firebaseWideID:
			return largeFirebaseANR("wide")
		case firebaseOversizedID:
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
		{"list_crashlytics_issues", nil, []string{firebaseCrash1ID, "FATAL", "21"}},
		{"get_crashlytics_stack", nil, []string{firebaseAnr1ID, "Thread main (crashed)", "Thread thread-2 (blamed)", "Thread thread-3", "Android (13)", "2.4.0 (102)", "BACKGROUND", "nativePollOnce", "FCM-RECEIVER", "Worker.kt:3"}},
		{"get_crashlytics_stack", map[string]any{"issue_id": firebaseCrash1ID}, []string{"example.Crash"}},
		{"get_crashlytics_stack", map[string]any{"issue_id": firebaseEmptyID}, []string{`"rows":[]`}},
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
	for _, issue := range []string{firebaseNoStackID, firebaseOversizedID, "bad&filter.issue.id=anr1"} {
		if _, err := call("get_crashlytics_stack", map[string]any{"issue_id": issue}); err == nil {
			t.Errorf("get_crashlytics_stack accepted %q", issue)
		}
	}
	if _, err := call("close_crashlytics_issue", map[string]any{"issue_id": firebaseAnr1ID}); err == nil {
		t.Error("unregistered write was accepted")
	}
	if len(upstream.writes) != 0 {
		t.Fatal("Firebase received a write")
	}
}

func largeFirebaseANR(kind string) string {
	threads := make([]Row, 120)
	for i := range threads {
		id := i + 1
		if kind == "shared" && id <= 117 {
			id = 1
		}
		class := "com.example.concurrent.ThreadPoolExecutor"
		if kind == "wide" && id <= 117 {
			class += strings.Repeat("<Generic>", 60)
		}
		var frames []Row
		for frame := 1; frame <= 10; frame++ {
			frames = append(frames, Row{
				"symbol": fmt.Sprintf("%s.worker%d.frame%d", class, id, frame),
				"file":   "ThreadPoolExecutor.java", "line": "42",
			})
		}
		threads[i] = Row{"name": "private-value", "frames": frames}
	}
	threads[117]["blamed"] = true
	threads[118]["crashed"] = true
	threads[119]["name"] = "main"
	body, _ := json.Marshal(Row{"events": []Row{{"issue": Row{"errorType": "ANR"}, "threads": threads}}})
	return string(body)
}

func TestFirebaseConnectorLargeANR(t *testing.T) {
	c, _, _ := registeredConnectors(t, firebaseConnector)
	gateway := connectorUpstream{connectors: map[string]*Connector{c.Slug: &c}, now: func() time.Time { return contractNow }}
	for kind, issue := range map[string]string{"shared": firebaseSharedID, "distinct": firebaseDistinctID, "wide": firebaseWideID} {
		t.Run(kind, func(t *testing.T) {
			out, err := gateway.CallTool(t.Context(), c.Slug, "", "get_crashlytics_stack", Row{"issue_id": issue})
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Content           []struct{ Text string }
				StructuredContent struct{ Rows []Row }
			}
			if err := json.Unmarshal(out, &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Content) != 1 || len(result.StructuredContent.Rows) != 1 {
				t.Fatal("expected one stack in both MCP result formats")
			}
			body := result.Content[0].Text
			var data struct{ Rows []Row }
			if len(body) > maxResultBytes || json.Unmarshal([]byte(body), &data) != nil || len(data.Rows) != 1 {
				t.Fatalf("missing or truncated result (%d bytes)", len(body))
			}
			stack := data.Rows[0]["stack"].(string)
			if data.Rows[0]["thread_count"] != float64(120) || result.StructuredContent.Rows[0]["stack"] != stack ||
				strings.Contains(string(out), "private-value") {
				t.Fatal("thread count, output parity or privacy check failed")
			}
			for i := 1; i <= 119; i++ {
				label := fmt.Sprintf("Thread thread-%d", i)
				if !regexp.MustCompile(label + `\b`).MatchString(stack) {
					t.Errorf("missing %s", label)
				}
			}
			for worker := 118; worker <= 120; worker++ {
				for frame := 1; frame <= 10; frame++ {
					want := fmt.Sprintf("worker%d.frame%d (", worker, frame)
					if !strings.Contains(stack, want) {
						t.Errorf("missing critical frame %s", want)
					}
				}
			}
			for _, want := range []string{"Thread main", "Thread thread-118 (blamed)", "Thread thread-119 (crashed)"} {
				if !strings.Contains(stack, want) {
					t.Errorf("missing %s", want)
				}
			}
			if kind == "shared" && (strings.Count(stack, "worker1.frame10") != 1 || strings.Contains(stack, "omitted")) {
				t.Error("identical worker stacks should be reported once in full")
			}
			if kind != "shared" && !strings.Contains(stack, "omitted") {
				t.Error("expected an explicit marker for omitted frames")
			}
			t.Logf("%d bytes, %v threads", len(body), data.Rows[0]["thread_count"])
		})
	}
}

func TestFirebaseConnectorDecember31Regression(t *testing.T) {
	const issue = "0123456789abcdef0123456789abcdef"
	const leak = "private-value"
	const event = `"eventTime":"2026-12-29T02:03:04Z","id":"private-value","sessionId":"private-value",
		"device":{"displayName":"private-value"},"operatingSystem":{"displayName":"private-value"},
		"processState":"private-value","issue":{"errorType":"ANR"}`
	upstream := newFakeService(t, func(path string, query url.Values) string {
		switch {
		case strings.HasSuffix(path, "/androidApps/1:123:android:abc"):
			return `{"appId":"1:123:android:abc","packageName":"private-value"}`
		case strings.HasSuffix(path, "/reports/topIssues"):
			return fmt.Sprintf(`{"groups":[{"issue":{"id":"private-value","errorType":"ANR"}},{"issue":{"id":%q,"errorType":"private-value","title":"private-value"}}]}`, issue)
		case query.Get("filter.issue.id") == "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa":
			return `{"events":[{"threads":[{"frames":[{"symbol":"android.os.MessageQueue.nativePollOnce"}]}]}]}`
		case query.Get("filter.issue.id") == issue:
			return `{"events":[
				{"version":{"buildVersion":"101"},"threads":[{"frames":[{"symbol":"wrongBuild"}]}]},
				{"version":{"displayName":"private-value (102)"},"threads":[{"frames":[{"symbol":"missingBuild"}]}]},
				{` + event + `,"version":{"displayName":"private-value (102)","displayVersion":"private-value","buildVersion":"102"},
				"threads":[{"name":"main (private-value)","frames":[{"symbol":"android.os.MessageQueue.nativePollOnce","file":"private-value"}]},
					{"name":"private-value","threadId":"876543210987","frames":[]}]}]}`
		}
		return `{"events":[{"issue":{"errorType":"ANR"},"threads":[{"frames":[{}]}]}]}`
	})
	env := firebaseTestEnv()
	c, _ := firebaseConnector(func(name string) string { return env[name] })
	firebaseTestTransport(t, &c, upstream.URL)
	gateway := connectorUpstream{connectors: map[string]*Connector{c.Slug: &c}, now: func() time.Time { return contractNow }}
	call := func(tool string, args Row) (string, error) {
		out, err := gateway.CallTool(t.Context(), c.Slug, "", tool, args)
		return string(out), err
	}
	t.Run("invalid explicit input never reaches Firebase", func(t *testing.T) {
		for _, args := range []Row{{"build_version": "102"}, {"issue_id": ""}, {"issue_id": nil}, {"issue_id": "bad/id"}, {"issue_id": leak}, {"issue_id": issue, "build_version": "10x"}} {
			if _, err := call("get_crashlytics_stack", args); err == nil {
				t.Errorf("accepted invalid explicit args %v", args)
			}
		}
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		if len(upstream.reads) != 0 {
			t.Errorf("invalid arguments triggered %d upstream reads", len(upstream.reads))
		}
	})
	t.Run("mismatched and missing builds are skipped before formatting", func(t *testing.T) {
		got, err := call("get_crashlytics_stack", Row{"issue_id": issue, "build_version": "102"})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{issue, "2026-12-29T02:03:04Z", "Thread main", "Thread thread-2", "android.os.MessageQueue.nativePollOnce", `"thread_count":2`, `"tags":""`, `"app_version":"102"`} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in result", want)
			}
		}
		for _, forbidden := range []string{leak, "876543210987", "wrongBuild", "missingBuild", `"tags":"nativePollOnce"`} {
			if strings.Contains(got, forbidden) {
				t.Errorf("result contained disallowed %q", forbidden)
			}
		}
		if _, err := call("get_crashlytics_stack", Row{"issue_id": issue, "build_version": "103"}); err == nil {
			t.Error("returned a stack when no event matched the requested build")
		}
	})
	t.Run("idle frame is preserved without a cause tag", func(t *testing.T) {
		got, err := call("get_crashlytics_stack", Row{"issue_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
		if err != nil || !strings.Contains(got, "android.os.MessageQueue.nativePollOnce") || !strings.Contains(got, `"tags":""`) {
			t.Errorf("idle stack missing or tagged as a cause (error: %v)", err)
		}
	})
	t.Run("empty frames are refused", func(t *testing.T) {
		if _, err := call("get_crashlytics_stack", Row{"issue_id": "fedcba9876543210fedcba9876543210"}); err == nil {
			t.Error("accepted an ANR with an empty frame object")
		}
	})
	t.Run("app and issue metadata do not echo upstream text", func(t *testing.T) {
		if got, err := call("get_android_app", nil); err == nil || strings.Contains(got, leak) || strings.Contains(fmt.Sprint(err), leak) {
			t.Error("accepted or echoed invalid package metadata")
		}
		got, err := call("list_crashlytics_issues", nil)
		if err != nil || strings.Contains(got, leak) || !strings.Contains(got, issue) {
			t.Errorf("unexpected issue metadata result (error: %v)", err)
		}
	})
}
