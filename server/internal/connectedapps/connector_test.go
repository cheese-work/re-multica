package connectedapps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"

	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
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
	setup   func(*testing.T, *Connector, string)
}{
	"sub2api": {
		env: func(base string) map[string]string {
			return map[string]string{"MULTICA_SUB2API_URL": base, "MULTICA_SUB2API_READ_KEY": contractSecret,
				"MULTICA_SUB2API_WORKSPACE_ID": "00000000-0000-0000-0000-000000000001"}
		},
		answer:  sub2apiFake(time.UTC),
		secrets: []string{contractSecret, "upstream-refresh-token", "upstream-key-value", "upstream-proxy-password"},
	},
	firebaseSlug: {
		env:     func(string) map[string]string { return firebaseTestEnv() },
		answer:  firebaseTestAnswer,
		secrets: []string{firebaseTestToken, "private-value", "connector@example.test", "user@example.test"},
		setup:   firebaseTestTransport,
	},
	sheetsSlug: {
		env:     func(string) map[string]string { return sheetsTestEnv() },
		answer:  sheetsTestAnswer,
		secrets: []string{"fixture-sheet", "private-token", sheetsTestToken},
		setup:   sheetsTestTransport,
	},
}

// sub2apiTrend answers like Sub2API: start_date and end_date select days in the
// requested zone (ICT here), but the date labels follow the database's zone.
func sub2apiTrend(query url.Values, database *time.Location) string {
	var labels []string
	sums := map[string][2]int{}
	for _, use := range []struct {
		at               time.Time
		requests, tokens int
	}{
		{time.Date(2030, 1, 1, 23, 30, 0, 0, ictZone), 5, 50},
		{time.Date(2030, 1, 2, 3, 0, 0, 0, ictZone), 1, 400},
		{time.Date(2030, 1, 2, 12, 0, 0, 0, ictZone), 2, 800},
	} {
		if day := use.at.Format(time.DateOnly); day < query.Get("start_date") || day > query.Get("end_date") {
			continue
		}
		label := use.at.In(database).Format(time.DateOnly)
		sum, seen := sums[label]
		if !seen {
			labels = append(labels, label)
		}
		sums[label] = [2]int{sum[0] + use.requests, sum[1] + use.tokens}
	}
	points := make([]string, 0, len(labels))
	for _, label := range labels {
		points = append(points, fmt.Sprintf(`{"date":%q,"api_key_id":9,"key_name":"team-desk-automation-runner","requests":%d,"tokens":%d,"key":"upstream-key-value"}`,
			label, sums[label][0], sums[label][1]))
	}
	return `{"data":{"trend":[` + strings.Join(points, ",") + `]}}`
}

func sub2apiFake(database *time.Location) func(string, url.Values) string {
	return func(path string, query url.Values) string {
		if path == "/api/v1/admin/dashboard/api-keys-trend" {
			return sub2apiTrend(query, database)
		}
		return sub2apiAccounts(path, query)
	}
}

func sub2apiAccounts(path string, query url.Values) string {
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
		return `{"data":{"total":8,"items":[` + strings.Join([]string{
			account(1, "openai", "oauth", codex(fresh, reset)),
			account(2, "openai", "oauth", codex(stale, reset)),
			account(3, "openai", "oauth", codex(fresh, past)),
			account(4, "openai", "oauth", ""),
			account(5, "anthropic", "oauth", ""),
			account(6, "anthropic", "setup-token", ""),
			account(7, "gemini", "oauth", ""),
			account(8, "anthropic", "setup-token", ""),
		}, ",") + `]}}`
	case "/api/v1/admin/accounts/5/usage":
		if query.Get("source") != "passive" {
			return ""
		}
		return fmt.Sprintf(`{"data":{"updated_at":%q,"five_hour":{"utilization":12.5,"resets_at":%q},"seven_day":{"utilization":0,"unknown":true}}}`, fresh, reset)
	case "/api/v1/admin/accounts/8/usage":
		// No session window, or an expired one.
		return fmt.Sprintf(`{"data":{"updated_at":%q,"five_hour":{"utilization":0,"resets_at":null}}}`, fresh)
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
	if fixture.setup != nil {
		fixture.setup(t, &c, upstream.URL)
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

// connectWrites records the only database operation an admitted connector
// needs. The HTTP handler test covers the real upsert and callback redirect.
type connectWrites struct {
	db.DBTX
	active int
}

func (d *connectWrites) QueryRow(context.Context, string, ...any) pgx.Row {
	d.active++
	return savedConnectorRow{}
}

type savedConnectorRow struct{}

func (savedConnectorRow) Scan(...any) error { return nil }

func TestConnectorContract_ConnectRejectsInvalidKey(t *testing.T) {
	for _, build := range connectorBuilders {
		c, _, secrets := registeredConnectors(t, build)
		t.Run(c.Slug, func(t *testing.T) {
			const rejectionBody = "fixture upstream rejection body"
			reject := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, rejectionBody, http.StatusUnauthorized)
			}))
			defer reject.Close()
			valid := c
			if setup := connectorFixtures[c.Slug].setup; setup != nil {
				setup(t, &c, reject.URL)
			} else {
				c.BaseURL = reject.URL
			}
			workspace, err := util.ParseUUID(c.WorkspaceID)
			if err != nil {
				t.Fatal(err)
			}
			app := RemoteApp{Slug: c.Slug, connector: &c}
			writes := &connectWrites{}
			s := &Service{
				q: db.New(writes), now: func() time.Time { return contractNow },
				remote: &remoteSupport{apps: map[string]RemoteApp{c.Slug: app}, box: passthroughSealer{}},
			}
			connect := func() error {
				t.Helper()
				ctx := t.Context()
				raw, err := s.BeginRemoteConnect(ctx, c.Slug, ScopeTeam, workspace, workspace, workspace, "", false)
				if err != nil {
					t.Fatal(err)
				}
				callback, err := url.Parse(raw)
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.CompleteRemoteConnect(ctx, callback.Query().Get("state"), callback.Query().Get("code"), "")
				return err
			}
			if err := connect(); !errors.Is(err, ConnectorKeyRejected) || writes.active != 0 {
				t.Fatalf("expected key rejection without an active connection: err=%v, active writes=%d", err, writes.active)
			} else {
				for _, private := range append([]string{c.Secret, reject.URL, rejectionBody}, secrets...) {
					if private != "" && strings.Contains(err.Error(), private) {
						t.Fatal("connect error exposes upstream details")
					}
				}
			}
			c = valid
			if err := connect(); err != nil || writes.active != 1 {
				t.Fatalf("valid key did not connect on retry: err=%v, active writes=%d", err, writes.active)
			}
		})
	}
}

func TestSub2APIConnectRejectsMissingReadPermissions(t *testing.T) {
	fixture := connectorFixtures["sub2api"]
	for _, denied := range []string{
		"/api/v1/admin/accounts/5/usage",
		"/api/v1/admin/dashboard/api-keys-trend",
	} {
		t.Run(denied, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == denied {
					http.Error(w, "fixture rejection", http.StatusForbidden)
					return
				}
				body := fixture.answer(r.URL.Path, r.URL.Query())
				if body == "" {
					http.NotFound(w, r)
					return
				}
				_, _ = fmt.Fprint(w, body)
			}))
			t.Cleanup(upstream.Close)
			env := fixture.env(upstream.URL)
			c, ok := Sub2APIConnector(func(key string) string { return env[key] })
			if !ok {
				t.Fatal("fixture connector is disabled")
			}
			if err := c.verifyRead(t.Context(), contractNow); !errors.Is(err, ConnectorKeyRejected) {
				t.Fatalf("verification with a missing permission: %v; want key rejection", err)
			}
		})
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
		points := c.Queries[0].Points(row, contractNow)
		window := row["window"].(string)
		if len(points) != 2 || points[0].Metric != "sub2api_quota_used_percent_"+window ||
			points[1].Metric != "sub2api_quota_pace_"+window {
			t.Fatalf("unexpected quota points for %v: %+v", row, points)
		}
		used, hasReading := row["used_percent"].(float64)
		if value := points[0].Value; hasReading != (value != nil) || value != nil && *value != used {
			t.Errorf("used-percent point does not match reading for %v", row)
		}
		// Account 1 has one day left in its seven-day window. Account 5 has
		// a reading but its reset is outside the five-hour window.
		if value := points[1].Value; row["account_id"] == int64(1) {
			if value == nil || *value != 7.0/15.0 {
				t.Errorf("expected pace 7/15 for %v, got %+v", row, points[1])
			}
		} else if value != nil {
			t.Errorf("expected null pace for %v, got %v", row, *value)
		}
	}
	// 2 is stale, 3 has reset since, 4 and 7 have no reading, 6 cannot be read,
	// 8 has no 5h window.
	want := "1/7d=40 2/7d=<nil> 3/7d=<nil> 4/7d=<nil> 5/5h=12.5 5/7d=<nil> 6/5h=<nil> 6/7d=<nil> 7/7d=<nil> 8/7d=<nil>"
	if strings.Join(got, " ") != want {
		t.Fatalf("rows = %v\nwant %s", got, want)
	}
	for _, read := range upstream.reads {
		if strings.Contains(read, "/usage") && !strings.HasSuffix(read, "source=passive") {
			t.Errorf("account usage must be read passively: %s", read)
		}
	}
}

func TestSub2APIKeyUsageCountsICTDays(t *testing.T) {
	// ictZone is the control: there the labels already are ICT days.
	for _, database := range []*time.Location{time.UTC, time.FixedZone("UTC+8", 8*60*60), ictZone} {
		upstream := newFakeService(t, sub2apiFake(database))
		c := Connector{Slug: "sub2api", BaseURL: upstream.URL, Header: "x-api-key", Secret: contractSecret}
		rows, err := sub2apiKeyUsage(context.Background(), c.get, contractNow)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, row := range rows {
			got = append(got, fmt.Sprintf("%v/%v=%v,%v", row["date"], row["key_id"], row["requests"], row["tokens"]))
		}
		if want := "2030-01-01/9=5,50 2030-01-02/9=3,1200"; strings.Join(got, " ") != want {
			t.Errorf("database in %s: rows = %v, want %s", database, got, want)
		}
	}
}

func TestSub2APINoAccountsIsAnEmptyList(t *testing.T) {
	upstream := newFakeService(t, func(string, url.Values) string { return `{"data":{"total":0,"items":[]}}` })
	c, _ := Sub2APIConnector(func(string) string { return "x" })
	c.BaseURL = upstream.URL
	rows, err := c.run(context.Background(), c.Queries[0], contractNow)
	if raw, _ := json.Marshal(rows); err != nil || string(raw) != "[]" {
		t.Fatalf("rows = %s, error = %v, want []", raw, err)
	}
}

// A read cut off by the time limit must fail, so stored values are cleared.
func TestSub2APIQuotaFailsWhenTimeRunsOut(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	get := func(_ context.Context, path string, _ url.Values, out any) error {
		if path == "/api/v1/admin/accounts" {
			return json.Unmarshal([]byte(`{"data":{"total":1,"items":[{"id":5,"platform":"anthropic","type":"oauth"}]}}`), out)
		}
		cancel()
		return ctx.Err()
	}
	if rows, err := sub2apiAccountQuota(ctx, get, contractNow); err == nil {
		t.Fatalf("rows = %v, want an error", rows)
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
