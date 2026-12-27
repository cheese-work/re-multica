package handler

import (
	"context"
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestPlanWorkspaceSetup_DuplicateSquadNames(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	a := dbfx.Agent(t, "leader", testRuntimeID)
	ids := []string{}
	for range 2 {
		ids = append(ids, dbfx.Insert(t, "squad", testutil.Cols{"workspace_id": testWorkspaceID, "name": "same", "leader_id": a, "creator_id": testUserID}))
	}
	body := strings.Replace(planChoice, `"selections":[]`, `"selections":["`+ids[0]+`","`+ids[1]+`","`+a+`"]`, 1)
	w := planSetup(t, testUserID, body)
	if w.Code != 200 || strings.Contains(w.Body.String(), "duplicate_item_name") {
		t.Fatalf("squad names need not be unique: %d %s", w.Code, w.Body.String())
	}
}

func startSetup(t *testing.T, user, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	api, ok := any(testHandler).(interface {
		ApplyWorkspaceSetup(http.ResponseWriter, *http.Request)
	})
	if !ok {
		t.Fatal("setup start API is missing")
	}
	r := withURLParam(httptest.NewRequest("POST", "/", strings.NewReader(body)), "id", testWorkspaceID)
	r.Header.Set("X-User-ID", user)
	r.Header.Set("X-Workspace-ID", testWorkspaceID)
	r.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	api.ApplyWorkspaceSetup(w, r)
	return w
}
func setupBody(t *testing.T, choice string) string {
	t.Helper()
	w := planSetup(t, testUserID, choice)
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body.String())
	}
	var plan map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]json.RawMessage{"choice": plan["choice"], "revision": plan["revision"], "expires_at": plan["expires_at"]})
	return string(b)
}
func setupCleanup(t *testing.T, key string) {
	t.Helper()
	t.Cleanup(func() {
		if _, err := testPool.Exec(context.Background(), "DELETE FROM workspace_setup WHERE owner_id=$1 AND idempotency_key=$2", testUserID, key); err != nil {
			t.Error(err)
		}
	})
}
func TestWorkspaceSetup_StartRetry(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	key := uuid.NewString()
	setupCleanup(t, key)
	body := setupBody(t, planChoice)
	w := startSetup(t, testUserID, key, body)
	if w.Code != 200 {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	retry := startSetup(t, testUserID, key, body)
	if retry.Code != 200 || retry.Body.String() != w.Body.String() {
		t.Fatalf("retry: %d %s", retry.Code, retry.Body.String())
	}
	if x := startSetup(t, testUserID, key, strings.Replace(body, "Replica", "Other", 1)); x.Code != 409 {
		t.Fatalf("key reuse: %d", x.Code)
	}
	var n int
	if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM workspace WHERE slug='replica-plan-test'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("workspace created: %d %v", n, err)
	}
}
func TestWorkspaceSetup_Concurrent(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	key := uuid.NewString()
	setupCleanup(t, key)
	body := setupBody(t, planChoice)
	out := make(chan *httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); out <- startSetup(t, testUserID, key, body) }()
	}
	wg.Wait()
	close(out)
	saved := ""
	for w := range out {
		if w.Code != 200 {
			t.Fatalf("concurrent: %d %s", w.Code, w.Body.String())
		}
		if saved != "" && saved != w.Body.String() {
			t.Fatal("two setups")
		}
		saved = w.Body.String()
	}
	var n int
	if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM workspace_setup WHERE owner_id=$1 AND idempotency_key=$2 AND reserved_slug IS NOT NULL", testUserID, key).Scan(&n); err != nil || n != 1 {
		t.Fatalf("reservations: %d %v", n, err)
	}
	other := uuid.NewString()
	setupCleanup(t, other)
	if w := startSetup(t, testUserID, other, body); w.Code != 409 {
		t.Fatalf("reserved slug adopted: %d", w.Code)
	}
}
func TestWorkspaceSetup_Stale(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	for _, change := range []string{"source", "target", "selection", "expired", "taken"} {
		t.Run(change, func(t *testing.T) {
			key := uuid.NewString()
			setupCleanup(t, key)
			body := setupBody(t, planChoice)
			switch change {
			case "source":
				label := dbfx.Insert(t, "issue_label", testutil.Cols{"workspace_id": testWorkspaceID, "name": "changed-source", "color": "red"})
				_ = label
			case "target":
				body = strings.Replace(body, "Replica", "Changed", 1)
			case "selection":
				body = strings.Replace(body, `"selections":[]`, `"selections":["`+testWorkspaceID+`"]`, 1)
			case "expired":
				var obj map[string]any
				json.Unmarshal([]byte(body), &obj)
				obj["expires_at"] = "2000-01-01T00:00:00Z"
				b, _ := json.Marshal(obj)
				body = string(b)
			case "taken":
				dbfx.Workspace(t, "Taken", "replica-plan-test")
			}
			w := startSetup(t, testUserID, key, body)
			if w.Code != 409 || !strings.Contains(w.Body.String(), "stale") {
				t.Fatalf("stale: %d %s", w.Code, w.Body.String())
			}
			var n int
			if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM workspace_setup WHERE owner_id=$1 AND idempotency_key=$2", testUserID, key).Scan(&n); err != nil || n != 0 {
				t.Fatalf("stale wrote: %d %v", n, err)
			}
		})
	}
}

func statusSetup(t *testing.T, user, id string) *httptest.ResponseRecorder {
	t.Helper()
	r := withURLParam(httptest.NewRequest("GET", "/", nil), "id", testWorkspaceID)
	chi.RouteContext(r.Context()).URLParams.Add("setupID", id)
	r.Header.Set("X-User-ID", user)
	r.Header.Set("X-Workspace-ID", testWorkspaceID)
	w := httptest.NewRecorder()
	testHandler.GetWorkspaceSetupStatus(w, r)
	return w
}
func ordinarySetupCreate(t *testing.T, slug string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"name":"Ordinary","slug":"`+slug+`"}`))
	r.Header.Set("X-User-ID", testUserID)
	w := httptest.NewRecorder()
	testHandler.CreateWorkspace(w, r)
	if w.Code == 201 {
		var obj struct{ ID string }
		if err := json.Unmarshal(w.Body.Bytes(), &obj); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := testPool.Exec(context.Background(), testutil.DeleteWorkspaceByID, obj.ID); err != nil {
				t.Error(err)
			}
		})
	}
	return w
}
func TestWorkspaceSetup_StatusAndLease(t *testing.T) {
	for _, mode := range []string{"live", "expired", "flag-off"} {
		t.Run(mode, func(t *testing.T) {
			withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
			key := uuid.NewString()
			setupCleanup(t, key)
			slug := "lease-" + uuid.NewString()
			body := setupBody(t, strings.Replace(planChoice, "replica-plan-test", slug, 1))
			w := startSetup(t, testUserID, key, body)
			if w.Code != 200 {
				t.Fatalf("start: %d %s", w.Code, w.Body.String())
			}
			var receipt setupReceipt
			if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}
			if x := statusSetup(t, testUserID, receipt.ID); x.Code != 200 {
				t.Fatalf("owner status: %d", x.Code)
			}
			other := dbfx.User(t, "Another owner", uuid.NewString()+"@example.test")
			dbfx.Member(t, testWorkspaceID, other, "owner")
			if x := statusSetup(t, other, receipt.ID); x.Code != 404 {
				t.Fatalf("other owner status: %d", x.Code)
			}
			if x := statusSetup(t, testUserID, "invalid"); x.Code != 400 {
				t.Fatalf("bad id: %d", x.Code)
			}
			if mode == "expired" {
				if _, err := testPool.Exec(context.Background(), "UPDATE workspace_setup SET expires_at=now()-interval '1 hour' WHERE id=$1", receipt.ID); err != nil {
					t.Fatal(err)
				}
				x := statusSetup(t, testUserID, receipt.ID)
				if x.Code != 200 || !strings.Contains(x.Body.String(), "expired") {
					t.Fatalf("expiry status: %d %s", x.Code, x.Body.String())
				}
			}
			if mode == "flag-off" {
				withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, false)
				if x := statusSetup(t, testUserID, receipt.ID); x.Code != 404 {
					t.Fatalf("off status: %d", x.Code)
				}
			}
			created := ordinarySetupCreate(t, slug)
			want := 201
			if mode == "live" {
				want = 409
			}
			if created.Code != want {
				t.Fatalf("ordinary create %s: %d %s", mode, created.Code, created.Body.String())
			}
		})
	}
}
func TestWorkspaceSetup_RefusalsAndSecrets(t *testing.T) {
	if w := startSetup(t, testUserID, "key", `{}`); w.Code != 404 {
		t.Fatalf("off: %d", w.Code)
	}
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	key := uuid.NewString()
	setupCleanup(t, key)
	body := setupBody(t, planChoice)
	other := dbfx.User(t, "Member", uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, other, "member")
	if w := startSetup(t, other, key, body); w.Code != 403 {
		t.Fatalf("member: %d", w.Code)
	}
	for _, bad := range []string{strings.Replace(body, `"choice":{`, `"choice":{"env":{"KEY":"secret-canary"},`, 1), body + ` {}`, `null`} {
		w := startSetup(t, testUserID, key, bad)
		if w.Code != 400 || strings.Contains(w.Body.String(), "secret-canary") {
			t.Fatalf("bad request: %d %s", w.Code, w.Body.String())
		}
	}
	if w := startSetup(t, testUserID, "", body); w.Code != 400 {
		t.Fatalf("missing key: %d", w.Code)
	}
}
func TestWorkspaceSetup_RetryAfterSourceChange(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	key := uuid.NewString()
	setupCleanup(t, key)
	body := setupBody(t, planChoice)
	first := startSetup(t, testUserID, key, body)
	if first.Code != 200 {
		t.Fatalf("start: %d %s", first.Code, first.Body.String())
	}
	dbfx.Insert(t, "issue_label", testutil.Cols{"workspace_id": testWorkspaceID, "name": "later", "color": "red"})
	// A new Handler simulates the process losing its memory after commit.
	old := testHandler
	clone := *testHandler
	testHandler = &clone
	defer func() { testHandler = old }()
	again := startSetup(t, testUserID, key, body)
	if again.Code != 200 || again.Body.String() != first.Body.String() {
		t.Fatalf("resume: %d %s", again.Code, again.Body.String())
	}
}

func TestWorkspaceSetup_CreateRace(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	key := uuid.NewString()
	setupCleanup(t, key)
	slug := "race-" + uuid.NewString()
	body := setupBody(t, strings.Replace(planChoice, "replica-plan-test", slug, 1))
	gate := make(chan struct{})
	out := make(chan int, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); <-gate; out <- startSetup(t, testUserID, key, body).Code }()
	go func() { defer wg.Done(); <-gate; out <- ordinarySetupCreate(t, slug).Code }()
	close(gate)
	wg.Wait()
	close(out)
	success, conflict := 0, 0
	for code := range out {
		switch code {
		case 200, 201:
			success++
		case 409:
			conflict++
		default:
			t.Fatalf("race status %d", code)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("race successes=%d conflicts=%d", success, conflict)
	}
}
func TestWorkspaceSetup_ReservationReclaimed(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	key := uuid.NewString()
	setupCleanup(t, key)
	body := setupBody(t, planChoice)
	first := startSetup(t, testUserID, key, body)
	if first.Code != 200 {
		t.Fatalf("first: %d", first.Code)
	}
	if _, err := testPool.Exec(context.Background(), "UPDATE workspace_setup SET expires_at=now()-interval '1 hour' WHERE owner_id=$1 AND idempotency_key=$2", testUserID, key); err != nil {
		t.Fatal(err)
	}
	next := uuid.NewString()
	setupCleanup(t, next)
	w := startSetup(t, testUserID, next, body)
	if w.Code != 200 || w.Body.String() == first.Body.String() {
		t.Fatalf("reclaim: %d %s", w.Code, w.Body.String())
	}
	old := startSetup(t, testUserID, key, body)
	if old.Code != 200 || !strings.Contains(old.Body.String(), "expired") {
		t.Fatalf("expired retry: %d %s", old.Code, old.Body.String())
	}
}

func TestWorkspaceSetup_FailedCommitRetry(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	key := uuid.NewString()
	setupCleanup(t, key)
	body := setupBody(t, planChoice)
	ctx := context.Background()
	// A deferred constraint trigger fails at COMMIT, after the INSERT succeeded.
	ddl := `CREATE FUNCTION rc800_fail_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.idempotency_key='` + key + `' THEN RAISE EXCEPTION 'test commit failure'; END IF; RETURN NEW; END $$;
 CREATE CONSTRAINT TRIGGER rc800_fail_commit AFTER INSERT ON workspace_setup DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION rc800_fail_commit()`
	if err := testutil.ExecDDL(ctx, testPool, ddl); err != nil {
		t.Fatal(err)
	}
	drop := func() {
		if err := testutil.ExecDDL(ctx, testPool, `DROP TRIGGER IF EXISTS rc800_fail_commit ON workspace_setup; DROP FUNCTION IF EXISTS rc800_fail_commit()`); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(drop)
	failed := startSetup(t, testUserID, key, body)
	if failed.Code != 500 {
		t.Fatalf("failed commit: %d %s", failed.Code, failed.Body.String())
	}
	var n int
	if err := testPool.QueryRow(ctx, "SELECT count(*) FROM workspace_setup WHERE owner_id=$1 AND idempotency_key=$2", testUserID, key).Scan(&n); err != nil || n != 0 {
		t.Fatalf("partial commit: %d %v", n, err)
	}
	drop()
	retry := startSetup(t, testUserID, key, body)
	if retry.Code != 200 {
		t.Fatalf("retry commit: %d %s", retry.Code, retry.Body.String())
	}
}
