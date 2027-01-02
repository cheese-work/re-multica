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
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/datakey"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestModelConnectionLeaseAndBudget(t *testing.T) {
	for _, tc := range []struct {
		model                      string
		reserve, charge, confirmed int
	}{
		{Sonnet, 1_120_000, 381, 300},
		{Opus, 2_240_000, 762, 600},
	} {
		t.Run(tc.model, func(t *testing.T) { replayModelConnection(t, tc.model, tc.reserve, tc.charge, tc.confirmed) })
	}
}

func TestModelRunAttemptMigrationRoundTrip(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL must point to a disposable PostgreSQL instance")
	}
	pool := testutil.IsolatedDB(t, dsn)
	ctx := t.Context()
	for _, direction := range []string{"down", "up"} {
		sql, err := os.ReadFile("../../migrations/990155_model_run_attempt." + direction + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", direction, err)
		}
		var attemptsExist, leasesExist bool
		err = pool.QueryRow(ctx, `SELECT to_regclass('model_run_attempt') IS NOT NULL, to_regclass('model_run_lease') IS NOT NULL`).
			Scan(&attemptsExist, &leasesExist)
		if err != nil || !leasesExist || attemptsExist != (direction == "up") {
			t.Fatalf("%s: attempt table = %v, legacy lease table = %v, error = %v", direction, attemptsExist, leasesExist, err)
		}
	}
}

func replayModelConnection(t *testing.T, model string, reserve, charge, confirmed int) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL must point to a disposable PostgreSQL instance")
	}
	ctx := t.Context()
	pool := testutil.IsolatedDB(t, dsn)
	f := testutil.New(pool, "", "")
	f.UserID = f.User(t, "Fixture", uuid.NewString()+"@example.test")
	f.WorkspaceID = f.Workspace(t, "Fixture", uuid.NewString())
	issueID := f.Issue(t, "Run")
	runtimeID := f.Runtime(t, "Fixture Claude", testutil.Cols{"provider": "claude", "pilot_generation": 1})
	agentID := f.Agent(t, "Fixture agent", runtimeID)
	claim := time.Now().Truncate(time.Microsecond)
	taskID := f.Task(t, agentID, testutil.Cols{"issue_id": issueID, "runtime_id": runtimeID, "status": "running", "dispatched_at": claim})
	ws, runtimeIDValue, task := fixtureID(t, f.WorkspaceID), fixtureID(t, runtimeID), fixtureID(t, taskID)
	keys, err := datakey.NewStaticKeyring(map[uint32][]byte{1: bytes.Repeat([]byte{3}, 32)})
	if err != nil {
		t.Fatal(err)
	}

	const dummyKey = "upstream-fixture"
	var calls atomic.Int32
	var hold, settle atomic.Bool
	type gatewayReply struct {
		status int
		body   string
	}
	var reply atomic.Pointer[gatewayReply]
	dispatched := make(chan struct{}, 1)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// An ephemeral loopback listener can receive anonymous health probes.
		if r.Method == http.MethodGet && r.URL.Path == "/" && r.URL.RawQuery == "" &&
			r.ContentLength == 0 && r.Header.Get("Authorization") == "" &&
			r.Header.Get("X-Api-Key") == "" && r.Header.Get("Cookie") == "" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+dummyKey || r.Header.Get("X-Api-Key") != "" {
			t.Error("proxy sent incorrect upstream authentication")
			http.Error(w, "authentication", 401)
			return
		}
		switch r.URL.Path {
		case "/v1/messages/count_tokens":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"input_tokens":100}`)
		case "/v1/messages":
			var request struct {
				Model     string
				MaxTokens int `json:"max_tokens"`
			}
			err := json.NewDecoder(r.Body).Decode(&request)
			if err == nil && request.MaxTokens == 1 && SupportsModel(request.Model) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"type":"message","model":%q}`, request.Model)
				return
			}
			if err != nil || request.Model != model {
				t.Errorf("dispatched model %q, want %q", request.Model, model)
			}
			if override := reply.Load(); override != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(override.status)
				fmt.Fprint(w, override.body)
				return
			}
			count := calls.Add(1)
			if settle.Load() && count%2 == 0 {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"type":"message","model":%q,"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":10,"cache_creation_input_tokens":20,"cache_read_input_tokens":10}}`, model)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			if !settle.Load() {
				fmt.Fprint(w, "event: message_start\ndata: {}\n\n")
			}
			w.(http.Flusher).Flush()
			if settle.Load() {
				fmt.Fprintf(w, "data: {\"type\":\"message_start\",\"message\":{\"model\":%q,\"usage\":{\"input_tokens\":100,\"cache_creation_input_tokens\":20,\"cache_read_input_tokens\":10}}}\n\n", model)
				fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":10}}\n\n")
				fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
			}
			if hold.Load() {
				dispatched <- struct{}{}
				<-r.Context().Done()
			}
		default:
			t.Errorf("unexpected upstream route %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	s := &Service{db: pool, keys: keys, upstream: upstream.URL, client: upstream.Client()}
	replica := *s
	if err := s.Save(ctx, ws, runtimeIDValue, f.WorkspaceID, Update{Credential: dummyKey}); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ctx, ws, runtimeIDValue, f.WorkspaceID, Update{Enabled: true}); err == nil {
		t.Fatal("an untested key enabled the connection")
	}
	legacy, err := keys.Seal([]byte("model_connection:"+f.WorkspaceID+":"+upstream.URL+":claude-haiku-4-5-20251001"), []byte(dummyKey))
	if err != nil {
		t.Fatal(err)
	}
	f.Exec(t, "UPDATE model_connection SET credential=$2 WHERE workspace_id=$1", ws, legacy)
	var stored []byte
	f.QueryRow(t, "SELECT credential FROM model_connection WHERE workspace_id=$1", ws).Scan(&stored)
	checks, err := s.Test(ctx, ws, f.WorkspaceID)
	if bytes.Contains(stored, []byte(dummyKey)) || err != nil || !checks.Passed() {
		t.Fatalf("encrypted connection did not pass its model checks: %+v, %v", checks, err)
	}
	if err := s.Save(ctx, ws, runtimeIDValue, f.WorkspaceID, Update{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if selected, err := s.Selected(ctx, ws, runtimeIDValue); !selected || err != nil {
		t.Fatalf("selected = %v, %v", selected, err)
	}
	if _, err := s.Open(ctx, ws, runtimeIDValue, task, claim.Add(time.Second), f.WorkspaceID); err == nil {
		t.Fatal("stale attempt received a token")
	}
	token, err := s.Open(ctx, ws, runtimeIDValue, task, claim, f.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := replica.Open(ctx, ws, runtimeIDValue, task, claim, f.WorkspaceID); err == nil {
		t.Fatal("replayed open minted another token")
	}
	if err := replica.Save(ctx, ws, runtimeIDValue, f.WorkspaceID, Update{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.Renew(ctx, task, runtimeIDValue, claim, token); err != nil {
		t.Fatal(err)
	}

	assertSource := func(id pgtype.UUID, expected string) {
		t.Helper()
		got, err := s.Source(ctx, id)
		data, marshalErr := json.Marshal(got)
		if err != nil || marshalErr != nil || string(data) != expected {
			t.Fatalf("model source = %s, want %s (read: %v, encode: %v)", data, expected, err, marshalErr)
		}
	}
	assertSource(task, `{"source":"multica","model":null,"requests":null,"charge_microusd":null}`)
	if err := s.RecordAttempt(ctx, task, claim, model); err != nil {
		t.Fatal(err)
	}
	request := func(server *Service, bearer, apiKey string, countTokens ...bool) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"fixture"}],"max_tokens":16,"stream":true}`, model)
		path := ProxyPath + "/v1/messages"
		if len(countTokens) != 0 {
			path += "/count_tokens"
		}
		r := httptest.NewRequestWithContext(ctx, "POST", path+"?beta=true", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+bearer)
		if apiKey != "" {
			r.Header.Set("X-Api-Key", apiKey)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		return w
	}
	if w := request(s, uuid.NewString(), ""); w.Code != 401 || calls.Load() != 0 {
		t.Fatalf("foreign model token: status %d, upstream %d", w.Code, calls.Load())
	}
	if w := request(s, token, "unused"); w.Code != 401 || calls.Load() != 0 {
		t.Fatalf("mixed authentication: status %d, upstream %d", w.Code, calls.Load())
	}

	hold.Store(true)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- request(s, token, "") }()
	select {
	case <-dispatched:
	case w := <-done:
		t.Fatalf("first dispatch failed: %d %s", w.Code, w.Body)
	case <-time.After(10 * time.Second):
		t.Fatal("first upstream dispatch timed out")
	}
	if w := request(&replica, token, ""); w.Code != 429 || strings.Contains(w.Body.String(), "workspace_model_spend_limit") || calls.Load() != 1 {
		t.Fatalf("replica bypassed the single slot: %d, %d calls", w.Code, calls.Load())
	}
	f.Exec(t, "UPDATE agent_task_queue SET status='cancelled' WHERE id=$1", task)
	select {
	case w := <-done:
		if w.Code != 200 || !strings.Contains(w.Body.String(), "message_start") {
			t.Fatalf("stream fixture: %d %s", w.Code, w.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("terminal run did not cancel upstream streaming")
	}
	if w := request(s, token, ""); w.Code != 401 {
		t.Fatalf("cancelled token code = %d", w.Code)
	}
	hold.Store(false)
	assertSource(task, fmt.Sprintf(`{"source":"multica","model":%q,"requests":1,"charge_microusd":null}`, model))

	// Retry through a second instance with the original logical run budget.
	retryID := f.Task(t, agentID, testutil.Cols{
		"issue_id": issueID, "runtime_id": runtimeID, "status": "running", "dispatched_at": claim, "retry_of_task_id": taskID,
	})
	retry := fixtureID(t, retryID)
	newToken, err := replica.Open(ctx, ws, runtimeIDValue, retry, claim, f.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordAttempt(ctx, retry, claim, model); err != nil {
		t.Fatal(err)
	}
	reply.Store(&gatewayReply{200, fmt.Sprintf(`{"type":"message","model":%q,"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":10}}`, model)})
	if w := request(&replica, newToken, ""); w.Code != 200 {
		t.Fatalf("retry response: %d %s", w.Code, w.Body)
	}
	assertSource(retry, fmt.Sprintf(`{"source":"multica","model":%q,"requests":1,"charge_microusd":%d}`, model, confirmed))
	reply.Store(nil)
	settle.Store(true)
	for i := range 8 {
		if w := request(&replica, newToken, "", true); w.Code != 200 {
			t.Fatalf("count_tokens %d: %d %s", i, w.Code, w.Body)
		}
		if w := request(&replica, newToken, ""); w.Code != 200 {
			t.Fatalf("settled request %d: %d %s", i, w.Code, w.Body)
		}
	}
	var spent int
	f.QueryRow(t, "SELECT reserved_microusd FROM model_run_budget WHERE run_id=$1", task).Scan(&spent)
	if want := reserve + 8*charge + confirmed; spent != want {
		t.Fatalf("logical run charge = %d, want %d", spent, want)
	}
	settle.Store(false)
	for i := 1; i < Budget/reserve; i++ {
		if w := request(&replica, newToken, ""); w.Code != 200 {
			t.Fatalf("request %d: %d %s", i, w.Code, w.Body)
		}
	}
	if w := request(&replica, newToken, ""); w.Code != 429 || !strings.Contains(w.Body.String(), "workspace_model_spend_limit") || int(calls.Load()) != Budget/reserve+8 {
		t.Fatalf("retry exceeded the logical run budget: status %d, calls %d", w.Code, calls.Load())
	}
	assertSource(retry, fmt.Sprintf(`{"source":"multica","model":%q,"requests":%d,"charge_microusd":null}`, model, 8+Budget/reserve))
	// Use a fresh logical run to probe gateway error accounting at the proxy boundary.
	errorTask := fixtureID(t, f.Task(t, agentID, testutil.Cols{
		"issue_id": issueID, "runtime_id": runtimeID, "status": "running", "dispatched_at": claim,
	}))
	errorToken, err := replica.Open(ctx, ws, runtimeIDValue, errorTask, claim, f.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		reject       gatewayReply
		clientStatus int
		attempts     int
		charge       int
	}{
		{"key quota admission", gatewayReply{429, `{"code":"API_KEY_QUOTA_EXHAUSTED","message":"quota exhausted"}`}, 429, 8, 0},
		{"subscription admission", gatewayReply{429, `{"code":"USAGE_LIMIT_EXCEEDED","message":"limit reached"}`}, 429, 1, 0},
		{"auth lookup overloaded", gatewayReply{503, `{"code":"API_KEY_AUTH_OVERLOADED","message":"auth unavailable"}`}, 502, 1, 0},
		{"unattributed bad request", gatewayReply{400, `{"type":"error","error":{"type":"invalid_request_error"}}`}, 400, 1, reserve},
		{"upstream rate limit", gatewayReply{429, `{"type":"error","error":{"type":"rate_limit_error","code":"API_KEY_QUOTA_EXHAUSTED"}}`}, 429, 1, reserve},
		{"unattributed unavailable", gatewayReply{503, `{"code":"INTERNAL_ERROR","message":"unavailable"}`}, 502, 1, reserve},
		{"mismatched status", gatewayReply{503, `{"code":"API_KEY_QUOTA_EXHAUSTED","message":"unavailable"}`}, 502, 1, reserve},
		{"truncated admission body", gatewayReply{429, `{"code":"API_KEY_QUOTA_EXHAUSTED","message":"quota exhausted"`}, 429, 1, reserve},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.Exec(t, "UPDATE model_run_budget SET reserved_microusd=0 WHERE run_id=$1", errorTask)
			reply.Store(&tc.reject)
			for i := range tc.attempts {
				w := request(&replica, errorToken, "")
				if w.Code != tc.clientStatus || strings.Contains(w.Body.String(), "workspace_model_spend_limit") {
					t.Fatalf("request %d: status %d, body %s", i, w.Code, w.Body)
				}
			}
			var actual int
			poolRow := pool.QueryRow(t.Context(), "SELECT reserved_microusd FROM model_run_budget WHERE run_id=$1", errorTask)
			if err := poolRow.Scan(&actual); err != nil {
				t.Fatal(err)
			}
			spent := tc.attempts * tc.charge
			if actual != spent {
				t.Fatalf("gateway error left %d micro-USD reserved, want %d", actual, spent)
			}
		})
		if t.Failed() {
			return
		}
	}
	// An oversized upstream usage report settles without overflowing stored spend.
	f.Exec(t, "UPDATE model_run_budget SET reserved_microusd=1 WHERE run_id=$1", errorTask)
	reply.Store(&gatewayReply{200, fmt.Sprintf(`{"type":"message","model":%q,"stop_reason":"end_turn","usage":{"input_tokens":9223372036854775807,"output_tokens":1}}`, model)})
	if w := request(&replica, errorToken, ""); w.Code != 200 {
		t.Fatalf("oversized usage response: %d %s", w.Code, w.Body)
	}
	f.QueryRow(t, "SELECT reserved_microusd FROM model_run_budget WHERE run_id=$1", errorTask).Scan(&spent)
	if spent != 2_147_483_647 {
		t.Fatalf("oversized usage left %d micro-USD reserved", spent)
	}
	if w := request(&replica, errorToken, ""); w.Code != 429 ||
		!strings.Contains(w.Body.String(), "workspace_model_spend_limit") || !strings.Contains(w.Body.String(), "remaining 0") {
		t.Fatalf("request after usage exceeded the budget: %d %s", w.Code, w.Body)
	}
	reply.Store(nil)
	settings, err := s.Get(ctx, ws)
	if err != nil || settings.ActiveRuns < 1 {
		t.Fatalf("active run count = %d, error = %v", settings.ActiveRuns, err)
	}
	if err := s.Save(ctx, ws, runtimeIDValue, f.WorkspaceID, Update{Credential: dummyKey, Revision: &settings.Revision}); err != nil {
		t.Fatal(err)
	}
	if w := request(&replica, newToken, ""); w.Code != 401 {
		t.Fatalf("replacement did not revoke active token: %d", w.Code)
	}
	if selected, err := s.Selected(ctx, ws, runtimeIDValue); err != nil || !selected {
		t.Fatalf("key replacement silently switched credentials: %v %v", selected, err)
	}
	freshTask := fixtureID(t, f.Task(t, agentID, testutil.Cols{"issue_id": issueID, "runtime_id": runtimeID, "status": "running", "dispatched_at": claim}))
	if _, err := s.Open(ctx, ws, runtimeIDValue, freshTask, claim, f.WorkspaceID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("new run could use untested replacement: %v", err)
	}
	if checks, err := s.Test(ctx, ws, f.WorkspaceID); err != nil || !checks.Passed() {
		t.Fatalf("replacement did not pass: %+v %v", checks, err)
	}
	newToken, err = s.Open(ctx, ws, runtimeIDValue, freshTask, claim, f.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Disable(ctx, ws, nil); err != nil {
		t.Fatal(err)
	}
	if w := request(&replica, newToken, ""); w.Code != 401 {
		t.Fatalf("disabled model token code = %d", w.Code)
	}
}

func fixtureID(t *testing.T, id string) pgtype.UUID {
	t.Helper()
	var value pgtype.UUID
	if err := value.Scan(id); err != nil {
		t.Fatal(err)
	}
	return value
}
