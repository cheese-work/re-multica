package connectedapps

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func sheetsTestEnv() map[string]string {
	return map[string]string{
		"MULTICA_GOOGLE_SHEETS_WORKSPACE_ID":         "00000000-0000-0000-0000-000000000001",
		"MULTICA_GOOGLE_SHEETS_SPREADSHEET_ID":       "fixture-sheet",
		"MULTICA_GOOGLE_SHEETS_RANGE":                "'Pilot Values'!A1:D2",
		"MULTICA_GOOGLE_SHEETS_SERVICE_ACCOUNT_JSON": `{"type":"service_account","client_email":"connector@example.test","private_key":"test-key"}`,
	}
}

func TestGoogleSheetsRegistration(t *testing.T) {
	env := sheetsTestEnv()
	configured := ConnectorsFromEnv(func(key string) string { return env[key] })
	if len(configured) != 1 || configured[0].Slug != "google-sheets-readonly" {
		t.Fatalf("expected one Google Sheets connector, got %d", len(configured))
	}
	for missing := range env {
		if got := ConnectorsFromEnv(func(key string) string {
			if key == missing {
				return ""
			}
			return env[key]
		}); len(got) != 0 {
			t.Errorf("connector enabled without %s", missing)
		}
	}
}

const sheetsTestToken = "ya29.synthetic-sheets-token"
const sheetsTestRow = `{"active":true,"package_name":"com.example.pilot"}`

func sheetsTestAnswer(path string, query url.Values) string {
	if path != "/v4/spreadsheets/fixture-sheet/values/'Pilot Values'!A1:D2" ||
		query.Get("majorDimension") != "ROWS" || query.Get("valueRenderOption") != "UNFORMATTED_VALUE" {
		return ""
	}
	return `{"range":"'Pilot Values'!A1:D2","majorDimension":"ROWS","values":[
		["active","api_token","package_name","notes"],[true,"private-token","com.example.pilot","unapproved notes"]]}`
}

func sheetsTestTransport(t *testing.T, c *Connector, fixtureURL string) {
	t.Helper()
	endpoint, err := url.Parse(fixtureURL)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the configured OAuth transport and replace only its network boundary.
	transport := *connectorHTTP
	transport.Transport = firebaseRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == "https://oauth2.googleapis.com/token" {
			if req.Method != http.MethodPost || req.ParseForm() != nil {
				t.Error("expected service account token exchange")
			}
			parts := strings.Split(req.PostForm.Get("assertion"), ".")
			if len(parts) != 3 {
				t.Error("expected a signed service account assertion")
			} else {
				payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
				var claims struct{ Scope string }
				if json.Unmarshal(payload, &claims) != nil || claims.Scope != "https://www.googleapis.com/auth/spreadsheets.readonly" {
					t.Error("expected only the Sheets read-only scope")
				}
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"access_token":"` + sheetsTestToken + `","token_type":"Bearer","expires_in":3600}`)),
			}, nil
		}
		if req.URL.Host != "sheets.googleapis.com" || req.Method != http.MethodGet ||
			req.Header.Get("Authorization") != "Bearer "+sheetsTestToken {
			t.Error("expected an authenticated GET to Sheets")
		}
		req = req.Clone(req.Context())
		req.URL.Scheme, req.URL.Host = endpoint.Scheme, endpoint.Host
		return http.DefaultTransport.RoundTrip(req)
	})
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]string{
		"type": "service_account", "client_email": "connector@example.test",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
	})
	if err != nil {
		t.Fatal(err)
	}
	c.client = sheetsServiceClient(string(raw), &transport)
}

func TestGoogleSheetsPilot(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("set DATABASE_URL to a migrated disposable Postgres database")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testutil.DatabaseURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f := testutil.New(pool, "", "")
	suffix := uuid.NewString()
	workspace := f.Workspace(t, "Sheets pilot", "sheets-"+suffix)
	actor := util.MustParseUUID(f.User(t, "Pilot admin", suffix+"@example.test"))
	workspaceID := util.MustParseUUID(workspace)
	env := sheetsTestEnv()
	env["MULTICA_GOOGLE_SHEETS_WORKSPACE_ID"] = workspace
	connectors := ConnectorsFromEnv(func(key string) string { return env[key] })
	if len(connectors) != 1 {
		t.Fatalf("expected one registered connector, got %d", len(connectors))
	}
	fixture := newFakeService(t, sheetsTestAnswer)
	sheetsTestTransport(t, &connectors[0], fixture.URL)
	s, err := New(Config{
		DB: pool, Queries: db.New(pool), SecretBox: passthroughSealer{},
		Connectors: connectors, TokenSecret: []byte("fixture"), PublicBaseURL: "https://example.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	catalog := s.Catalog(ctx, workspaceID)
	apps := s.RemoteApps()
	index := slices.IndexFunc(apps, func(app RemoteApp) bool {
		return app.Slug == sheetsSlug && app.ServesWorkspace(workspace) && catalog.Allows(app.Slug)
	})
	if index < 0 {
		t.Fatal("connector missing from the workspace catalog")
	}
	app := apps[index]
	if !app.TeamOnly() || !app.ServerConfigured() || app.ServesWorkspace(uuid.NewString()) {
		t.Fatal("connector missing from the workspace catalog")
	}
	redirect, err := s.BeginRemoteConnect(ctx, sheetsSlug, ScopeTeam, workspaceID, workspaceID, actor, "", false)
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(redirect)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CompleteRemoteConnect(ctx, target.Query().Get("state"), target.Query().Get("code"), ""); err != nil {
		t.Fatal(err)
	}
	tools, err := s.ListRemoteTools(ctx, workspaceID, actor, sheetsSlug)
	if err != nil || len(tools) != 1 || tools[0].Name != "get_pilot_row" {
		t.Fatalf("expected one read tool, got %d: %v", len(tools), err)
	}
	result, err := s.remote.upstream.CallTool(ctx, app.Endpoint, "", tools[0].Name, nil)
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		StructuredContent struct{ Rows []json.RawMessage }
	}
	if err := json.Unmarshal(result, &output); err != nil {
		t.Fatal(err)
	}
	rows := output.StructuredContent.Rows
	if len(rows) != 1 || string(rows[0]) != sheetsTestRow ||
		strings.Contains(string(result), "private-token") || strings.Contains(string(result), sheetsTestToken) ||
		strings.Contains(string(result), "unapproved notes") || strings.Contains(string(result), "fixture-sheet") {
		t.Fatal("expected precisely one allowlisted typed row")
	}
	if _, err := s.remote.upstream.CallTool(ctx, app.Endpoint, "", "update_values", nil); err == nil {
		t.Fatal("unexpected write tool")
	}
	t.Logf("Catalog: %s, tool: %s, row: %s", app.Name, tools[0].Name, rows[0])
}

func TestGoogleSheetsSchemaDrift(t *testing.T) {
	for name, answer := range map[string]string{
		"missing header":             `{"values":[["package_name","enabled"],["com.example.pilot",true]]}`,
		"duplicate header":           `{"values":[["package_name","active","active"],["com.example.pilot",true,false]]}`,
		"missing cell":               `{"values":[["package_name","active"],["com.example.pilot"]]}`,
		"wrong type":                 `{"values":[["package_name","active"],["com.example.pilot","true"]]}`,
		"extra row":                  `{"values":[["package_name","active"],["com.example.pilot",true],["com.example.other",false]]}`,
		"credential in allowed cell": `{"values":[["package_name","active"],["ya29.synthetictoken",true]]}`,
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newFakeService(t, func(string, url.Values) string { return answer })
			env := sheetsTestEnv()
			connectors := ConnectorsFromEnv(func(key string) string { return env[key] })
			c := connectors[0]
			sheetsTestTransport(t, &c, fixture.URL)
			if rows, err := c.run(t.Context(), c.Queries[0], contractNow); err == nil || len(rows) != 0 ||
				strings.Contains(err.Error(), "synthetictoken") {
				t.Fatal("expected response refusal without returning any cell data")
			}
		})
	}
}
