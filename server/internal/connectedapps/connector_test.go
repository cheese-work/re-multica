package connectedapps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

var contractNow = time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)

const contractSecret = "test-connector-read-key"

// connectorFixtures is the fake service behind each registered connector: the
// settings that turn it on and what it answers. Every answer carries secrets a
// connector must drop.
var connectorFixtures = map[string]struct {
	env     func(baseURL string) map[string]string
	answer  func(path string, query url.Values) string
	secrets []string
}{
	"sub2api": {
		env: func(base string) map[string]string {
			return map[string]string{"MULTICA_SUB2API_URL": base, "MULTICA_SUB2API_READ_KEY": contractSecret,
				"MULTICA_SUB2API_WORKSPACE_ID": "00000000-0000-0000-0000-000000000001"}
		},
		answer:  sub2apiFake,
		secrets: []string{contractSecret, "upstream-refresh-token", "upstream-key-value", "upstream-proxy-password"},
	},
}

func sub2apiFake(path string, query url.Values) string {
	fresh := contractNow.Add(-10 * time.Minute).Format(time.RFC3339)
	stale := contractNow.Add(-2 * time.Hour).Format(time.RFC3339)
	reset := contractNow.Add(24 * time.Hour).Format(time.RFC3339)
	past := contractNow.Add(-time.Minute).Format(time.RFC3339)
	account := func(id int, platform, kind, extra string) string {
		return fmt.Sprintf(`{"id":%d,"name":"account %d","platform":%q,"type":%q,"extra":{%s},
			"credentials":{"refresh_token":"upstream-refresh-token"},"proxy":{"password":"upstream-proxy-password"}}`, id, id, platform, kind, extra)
	}
	codex := func(at, resetsAt string) string {
		return fmt.Sprintf(`"codex_7d_used_percent":40,"codex_7d_reset_at":%q,"codex_usage_updated_at":%q`, resetsAt, at)
	}
	switch path {
	case "/api/v1/admin/accounts":
		return `{"data":{"total":7,"items":[` + strings.Join([]string{
			account(1, "openai", "oauth", codex(fresh, reset)),
			account(2, "openai", "oauth", codex(stale, reset)),
			account(3, "openai", "oauth", codex(fresh, past)),
			account(4, "openai", "oauth", ""),
			account(5, "anthropic", "oauth", ""),
			account(6, "anthropic", "setup-token", ""),
			account(7, "gemini", "oauth", ""),
		}, ",") + `]}}`
	case "/api/v1/admin/accounts/5/usage":
		if query.Get("source") != "passive" {
			return ""
		}
		return fmt.Sprintf(`{"data":{"updated_at":%q,"five_hour":{"utilization":12.5,"resets_at":%q},"seven_day":{"utilization":0,"unknown":true}}}`, fresh, reset)
	case "/api/v1/admin/dashboard/api-keys-trend":
		return `{"data":{"trend":[{"date":"2030-01-02","api_key_id":9,"key_name":"team-desk-automation-runner","requests":3,"tokens":1200,"key":"upstream-key-value"}]}}`
	}
	return ""
}

type fakeService struct {
	*httptest.Server
	mu     sync.Mutex
	writes []string
	reads  []string
}

func newFakeService(t *testing.T, answer func(string, url.Values) string) *fakeService {
	t.Helper()
	f := &fakeService{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method != http.MethodGet {
			f.writes = append(f.writes, r.Method+" "+r.URL.Path)
			return
		}
		f.reads = append(f.reads, r.URL.RequestURI())
		body := answer(r.URL.Path, r.URL.Query())
		if body == "" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(f.Close)
	return f
}

// contractViolations is the one contract every connector meets: it is off the
// write path, its results match the schema it advertises, and no result holds
// a secret.
func contractViolations(c Connector, upstream *fakeService, secrets []string) []string {
	var out []string
	u := connectorUpstream{connectors: map[string]*Connector{c.Slug: &c}, now: func() time.Time { return contractNow }}
	tools, _ := u.ListTools(context.Background(), c.Slug, "")
	if len(tools) == 0 {
		out = append(out, "no queries")
	}
	for _, raw := range tools {
		var tool struct {
			Name         string `json:"name"`
			OutputSchema any    `json:"outputSchema"`
			Annotations  struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
		}
		if json.Unmarshal(raw, &tool) != nil || tool.OutputSchema == nil {
			out = append(out, "tool without an output schema")
		}
		if !tool.Annotations.ReadOnlyHint || Classify(c.Slug, tool.Name, []string{"readOnlyHint"}) != ClassRead {
			out = append(out, tool.Name+": not classified as a read")
		}
		result, err := u.CallTool(context.Background(), c.Slug, "", tool.Name, nil)
		if err != nil {
			out = append(out, err.Error())
		}
		for _, secret := range secrets {
			if strings.Contains(string(result), secret) {
				out = append(out, tool.Name+": returns a secret")
			}
		}
	}
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	for _, w := range upstream.writes {
		out = append(out, "writes: "+w)
	}
	return out
}

func registeredConnectors(t *testing.T, build func(func(string) string) (Connector, bool)) (Connector, *fakeService, []string) {
	t.Helper()
	probe, _ := build(func(string) string { return "x" })
	fixture, ok := connectorFixtures[probe.Slug]
	if !ok {
		t.Fatalf("connector %q has no contract fixture", probe.Slug)
	}
	upstream := newFakeService(t, fixture.answer)
	env := fixture.env(upstream.URL)
	c, ok := build(func(k string) string { return env[k] })
	if !ok {
		t.Fatalf("connector %q did not turn on with its fixture settings", probe.Slug)
	}
	return c, upstream, fixture.secrets
}

func TestConnectorContract(t *testing.T) {
	for _, build := range connectorBuilders {
		c, upstream, secrets := registeredConnectors(t, build)
		if v := contractViolations(c, upstream, secrets); len(v) > 0 {
			t.Errorf("%s: %v", c.Slug, v)
		}
	}
}

func TestConnectorContractRefuses(t *testing.T) {
	answer := func(string, url.Values) string { return `{"value":"ok","token":"upstream-token-value"}` }
	query := func(value func(ctx context.Context, get Get, c *Connector) (Row, error), c *Connector) Query {
		return Query{Name: "get_value", Fields: []Field{{Name: "value", Type: "string"}},
			Run: func(ctx context.Context, get Get, _ time.Time) ([]Row, error) {
				row, err := value(ctx, get, c)
				return []Row{row}, err
			}}
	}
	cases := map[string]struct {
		run  func(ctx context.Context, get Get, c *Connector) (Row, error)
		want string
	}{
		"writes": {func(_ context.Context, _ Get, c *Connector) (Row, error) {
			res, err := http.Post(c.BaseURL+"/accounts", "application/json", nil)
			if err == nil {
				res.Body.Close()
			}
			return Row{"value": "ok"}, err
		}, "writes: POST /accounts"},
		"extra field": {func(context.Context, Get, *Connector) (Row, error) { return Row{"value": "ok", "other": 1}, nil }, "schema"},
		"wrong type":  {func(context.Context, Get, *Connector) (Row, error) { return Row{"value": int64(1)}, nil }, "schema"},
		"null":        {func(context.Context, Get, *Connector) (Row, error) { return Row{"value": nil}, nil }, "schema"},
		"own key":     {func(_ context.Context, _ Get, c *Connector) (Row, error) { return Row{"value": "key " + c.Secret}, nil }, "contains a credential"},
		"token shape": {func(context.Context, Get, *Connector) (Row, error) {
			return Row{"value": "sk-" + strings.Repeat("a", 24)}, nil
		}, "contains a credential"},
		"upstream secret": {func(ctx context.Context, get Get, _ *Connector) (Row, error) {
			var out struct{ Token string }
			err := get(ctx, "/v", nil, &out)
			return Row{"value": out.Token}, err
		}, "returns a secret"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			upstream := newFakeService(t, answer)
			c := Connector{Slug: "bad", BaseURL: upstream.URL, Header: "x-api-key", Secret: contractSecret}
			c.Queries = []Query{query(tc.run, &c)}
			got := contractViolations(c, upstream, []string{contractSecret, "upstream-token-value"})
			if !strings.Contains(strings.Join(got, "; "), tc.want) {
				t.Fatalf("violations = %v, want %q", got, tc.want)
			}
		})
	}
}

func TestSub2APIMissingAndStaleAreNull(t *testing.T) {
	c, upstream, _ := registeredConnectors(t, Sub2APIConnector)
	rows, err := c.run(context.Background(), c.Queries[0], contractNow)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, row := range rows {
		got = append(got, fmt.Sprintf("%v/%v=%v", row["account_id"], row["window"], row["used_percent"]))
		for _, p := range c.Queries[0].Points(row, contractNow) {
			if (p.Value == nil) != (row["used_percent"] == nil) {
				t.Errorf("point for %v has value %v", row, p.Value)
			}
		}
	}
	// 2 is stale, 3 has reset since, 4 and 7 have no reading, 6 cannot be read.
	want := "1/7d=40 2/7d=<nil> 3/7d=<nil> 4/7d=<nil> 5/5h=12.5 5/7d=<nil> 6/5h=<nil> 6/7d=<nil> 7/7d=<nil>"
	if strings.Join(got, " ") != want {
		t.Fatalf("rows = %v\nwant %s", got, want)
	}
	for _, read := range upstream.reads {
		if strings.Contains(read, "/usage") && !strings.HasSuffix(read, "source=passive") {
			t.Errorf("account usage must be read passively: %s", read)
		}
	}
}

func TestConnectorErrorsHideTheServiceAndTheKey(t *testing.T) {
	var followed bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer target.Close()
	redirect := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusFound))
	defer redirect.Close()
	for _, base := range []string{redirect.URL, "http://127.0.0.1:1"} {
		c := Connector{Slug: "sub2api", BaseURL: base, Header: "x-api-key", Secret: contractSecret}
		err := c.get(context.Background(), "/v", nil, &struct{}{})
		if err == nil || strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), contractSecret) {
			t.Fatalf("error = %v", err)
		}
	}
	if followed {
		t.Fatal("a redirect must not be followed: it would carry the key")
	}
}

func TestConnectorsNeedEverySetting(t *testing.T) {
	env := connectorFixtures["sub2api"].env("https://sub2api.test")
	get := func(k string) string { return env[k] }
	if len(ConnectorsFromEnv(get)) != 1 {
		t.Fatal("a complete configuration turns the connector on")
	}
	for missing := range env {
		if got := ConnectorsFromEnv(func(k string) string {
			if k == missing {
				return ""
			}
			return env[k]
		}); len(got) != 0 {
			t.Errorf("without %s the connector must be off", missing)
		}
	}
}
