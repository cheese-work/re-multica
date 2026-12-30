package modelconnection

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/datakey"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestModelChecksGateSettings(t *testing.T) {
	t.Setenv("MULTICA_MODEL_CONNECTION_UPSTREAM", "")
	unconfigured, err := FromEnvironment(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL must point to a disposable PostgreSQL instance")
	}
	ctx := t.Context()
	pool := testutil.IsolatedDB(t, dsn)
	f := testutil.New(pool, "", "")
	actor := f.User(t, "Fixture owner", uuid.NewString()+"@example.test")
	f.UserID = actor
	f.WorkspaceID = f.Workspace(t, "Fixture", uuid.NewString())
	ws := fixtureID(t, f.WorkspaceID)
	eligible := f.Runtime(t, "Eligible", testutil.Cols{"provider": "claude", "pilot_generation": 1})
	ineligible := f.Runtime(t, "Ineligible", testutil.Cols{"provider": "claude"})
	runtime := fixtureID(t, eligible)
	checks, err := unconfigured.Test(ctx, ws, f.WorkspaceID)
	if err != nil || checks.Sonnet != "server_unconfigured" || checks.Opus != "server_unconfigured" {
		t.Fatalf("unconfigured: %+v %v", checks, err)
	}

	var reply atomic.Pointer[struct {
		status int
		body   string
	}]
	var block atomic.Bool
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		var input struct {
			Model     string
			MaxTokens int `json:"max_tokens"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&input) != nil ||
			!SupportsModel(input.Model) || input.MaxTokens != 1 ||
			!strings.HasPrefix(r.Header.Get("Authorization"), "Bearer fixture-") {
			t.Error("unexpected model check request")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if input.Model == Opus {
			if block.Load() {
				started <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}
			if response := reply.Load(); response != nil {
				w.WriteHeader(response.status)
				fmt.Fprint(w, response.body)
				return
			}
		}
		fmt.Fprintf(w, `{"type":"message","model":%q}`, input.Model)
	}))
	defer gateway.Close()
	keys, err := datakey.NewStaticKeyring(map[uint32][]byte{1: bytes.Repeat([]byte{3}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{db: pool, keys: keys, upstream: gateway.URL, client: gateway.Client()}
	config, err := s.Get(ctx, ws)
	if err != nil || config.Configured || len(config.EligibleIDs) != 1 || config.EligibleIDs[0] != eligible {
		t.Fatalf("initial settings: %+v %v", config, err)
	}
	initial := Update{Credential: "fixture-secret", Actor: fixtureID(t, actor), Revision: &config.Revision}
	if err := s.Save(ctx, ws, fixtureID(t, ineligible), f.WorkspaceID, initial); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("ineligible machine accepted: %v", err)
	}
	if err := s.Save(ctx, ws, runtime, f.WorkspaceID, initial); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, ws, runtime, f.WorkspaceID, initial); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("stale first save accepted: %v", err)
	}
	config, err = s.Get(ctx, ws)
	raw, _ := json.Marshal(config)
	if err != nil || !config.Configured || config.KeySavedAt == nil || config.KeySavedBy != "Fixture owner" ||
		bytes.Contains(raw, []byte(initial.Credential)) {
		t.Fatalf("saved settings invalid: %v", err)
	}

	for _, tc := range []struct {
		status       int
		body, reason string
	}{
		{401, "", "key_rejected"},
		{403, "", "model_unavailable"},
		{429, `{"code":"API_KEY_QUOTA_EXHAUSTED","message":"quota"}`, "quota_exhausted"},
		{429, "", "rate_limited"},
		{503, "", "gateway_unreachable"},
		{200, `{"type":"message","model":"other"}`, "model_unavailable"},
	} {
		reply.Store(&struct {
			status int
			body   string
		}{tc.status, tc.body})
		checks, err := s.Test(ctx, ws, f.WorkspaceID)
		if err != nil || checks.Sonnet != "passed" || checks.Opus != tc.reason || checks.TestedAt == nil {
			t.Fatalf("check %s: %+v %v", tc.reason, checks, err)
		}
		if err := s.Save(ctx, ws, runtime, f.WorkspaceID, Update{Enabled: true}); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("partial check enabled connection: %v", err)
		}
	}
	reply.Store(nil)
	block.Store(true)
	testResult := make(chan error, 1)
	go func() {
		_, err := s.Test(ctx, ws, f.WorkspaceID)
		testResult <- err
	}()
	select {
	case <-started:
	case err := <-testResult:
		t.Fatalf("check did not reach Opus: %v", err)
	}
	if err := s.Save(ctx, ws, runtime, f.WorkspaceID, Update{Credential: "fixture-replacement", Revision: &config.Revision}); err != nil {
		t.Fatal(err)
	}
	release <- struct{}{}
	if err := <-testResult; !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("check for replaced credential was accepted: %v", err)
	}
	block.Store(false)
	if err := s.Save(ctx, ws, runtime, f.WorkspaceID, Update{Enabled: true}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("replacement enabled without checks: %v", err)
	}
	if checks, err := s.Test(ctx, ws, f.WorkspaceID); err != nil || !checks.Passed() {
		t.Fatalf("replacement check: %+v %v", checks, err)
	}
	if err := s.Save(ctx, ws, runtime, f.WorkspaceID, Update{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	config, err = s.Get(ctx, ws)
	if err != nil || !config.Enabled || !config.Passed() || config.EnabledAt == nil {
		t.Fatalf("enabled settings: %+v %v", config, err)
	}

	agentID := f.Agent(t, "Fixture agent", eligible)
	issueID := f.Issue(t, "Fixture issue")
	claim := time.Now().UTC().Truncate(time.Microsecond)
	openRun := func(t *testing.T) error {
		t.Helper()
		task := f.Task(t, agentID, testutil.Cols{
			"issue_id": issueID, "runtime_id": eligible, "status": "running", "dispatched_at": claim,
		})
		_, err := s.Open(ctx, ws, runtime, fixtureID(t, task), claim, f.WorkspaceID)
		return err
	}
	for _, tc := range []struct {
		status int
		reason string
	}{
		{http.StatusTooManyRequests, "rate_limited"},
		{http.StatusServiceUnavailable, "gateway_unreachable"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			reply.Store(nil)
			if checks, err := s.Test(ctx, ws, f.WorkspaceID); err != nil || !checks.Passed() {
				t.Fatalf("control retest: %+v %v", checks, err)
			}
			reply.Store(&struct {
				status int
				body   string
			}{status: tc.status})
			if checks, err := s.Test(ctx, ws, f.WorkspaceID); err != nil || checks.Sonnet != "passed" || checks.Opus != tc.reason {
				t.Fatalf("transient retest: %+v %v", checks, err)
			}
			if err := openRun(t); err != nil {
				t.Fatalf("transient retest blocked a new run: %v", err)
			}
		})
	}
	if err := s.Save(ctx, ws, runtime, f.WorkspaceID, Update{Credential: "fixture-unverified"}); err != nil {
		t.Fatal(err)
	}
	if checks, err := s.Test(ctx, ws, f.WorkspaceID); err != nil || checks.Opus != "gateway_unreachable" {
		t.Fatalf("transient test of replacement: %+v %v", checks, err)
	}
	if err := openRun(t); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("unverified replacement acquired a lease: %v", err)
	}
	reply.Store(nil)

	var before, after []byte
	f.QueryRow(t, "SELECT credential FROM model_connection WHERE workspace_id=$1", ws).Scan(&before)
	for _, direction := range []string{"down", "up"} {
		ddl, err := os.ReadFile("../../migrations/990100_model_connection_checks." + direction + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		f.Exec(t, string(ddl))
	}
	f.QueryRow(t, "SELECT credential FROM model_connection WHERE workspace_id=$1", ws).Scan(&after)
	if !bytes.Equal(before, after) {
		t.Fatal("migration replay changed saved credentials")
	}
	if checks, err := s.Test(ctx, ws, f.WorkspaceID); err != nil || !checks.Passed() {
		t.Fatalf("migration replay could not use the saved key: %+v %v", checks, err)
	}
}
