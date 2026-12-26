package service

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type cacheAlarmFixture struct {
	*testutil.Fixture
	svc     *CacheAlarmService
	ownerID string
}

func newCacheAlarmFixture(t *testing.T) *cacheAlarmFixture {
	t.Helper()
	pool := sharedTestPool(t)
	fx := testutil.New(pool, "", "")
	slug := "cache-alarm-" + uuid.NewString()[:8]
	fx.UserID = fx.User(t, "Cache Admin", slug+"-admin@example.test")
	fx.WorkspaceID = fx.Workspace(t, slug, slug)
	fx.Member(t, fx.WorkspaceID, fx.UserID, "admin")
	ownerID := fx.User(t, "Cache Owner", slug+"-owner@example.test")
	fx.Member(t, fx.WorkspaceID, ownerID, "member")
	fx.Cleanup(t, `DELETE FROM task_usage_hourly WHERE workspace_id = $1`, fx.WorkspaceID)
	fx.Cleanup(t, `DELETE FROM metric_point WHERE workspace_id = $1`, fx.WorkspaceID)
	fx.Cleanup(t, `DELETE FROM inbox_item WHERE workspace_id = $1`, fx.WorkspaceID)
	return &cacheAlarmFixture{Fixture: fx, ownerID: ownerID, svc: &CacheAlarmService{
		Queries: db.New(pool), TxStarter: pool, Bus: events.New(),
	}}
}

func (f *cacheAlarmFixture) agent(t *testing.T, name, ownerID string) string {
	t.Helper()
	return f.Agent(t, name, f.Runtime(t, name+" runtime"), testutil.Cols{"owner_id": ownerID})
}

// usage stores one ICT day of rolled-up usage at noon ICT.
func (f *cacheAlarmFixture) usage(t *testing.T, agentID, day, provider string, input, cacheRead, cacheWrite int64) {
	t.Helper()
	f.Exec(t, `INSERT INTO task_usage_hourly
		(bucket_hour, workspace_id, runtime_id, agent_id, provider, model,
		 input_tokens, cache_read_tokens, cache_write_tokens)
		VALUES (($1::date + time '05:00') AT TIME ZONE 'UTC', $2, gen_random_uuid(), $3, $4, 'm', $5, $6, $7)`,
		day, f.WorkspaceID, agentID, provider, input, cacheRead, cacheWrite)
}

func (f *cacheAlarmFixture) check(t *testing.T, day string) {
	t.Helper()
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Check(context.Background(), d); err != nil {
		t.Fatalf("Check(%s): %v", day, err)
	}
}

func (f *cacheAlarmFixture) alarms(t *testing.T, recipientID, agentID string) int {
	t.Helper()
	return f.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id = $1 AND recipient_id = $2
		AND type = 'agent_cache_alarm' AND details->>'agent_id' = $3`, f.WorkspaceID, recipientID, agentID)
}

// The rows in testdata are the usage of six agents from 18 to 25 Dec 2026, cut at
// ICT midnight, renamed and rounded to two digits: agent-a lost its prompt cache,
// the agents on codex did not.
func TestCacheAlarmReplay18To25Dec(t *testing.T) {
	f := newCacheAlarmFixture(t)
	raw, err := os.ReadFile("testdata/cache_alarm_replay.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Agent      string `json:"agent"`
		Day        string `json:"day"`
		Provider   string `json:"provider"`
		Input      int64  `json:"input"`
		CacheRead  int64  `json:"cache_read"`
		CacheWrite int64  `json:"cache_write"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	agents := map[string]string{}
	for _, r := range rows {
		if agents[r.Agent] == "" {
			agents[r.Agent] = f.agent(t, r.Agent, f.ownerID)
		}
		f.usage(t, agents[r.Agent], r.Day, r.Provider, r.Input, r.CacheRead, r.CacheWrite)
	}

	fired := map[string]string{}
	for day := 18; day <= 25; day++ {
		date := time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		f.check(t, date)
		for name, id := range agents {
			if n := f.alarms(t, f.ownerID, id); n > 0 && fired[name] == "" {
				fired[name] = date
			} else if n > 1 {
				t.Fatalf("%s: %d messages by %s, want one for the whole drop", name, n, date)
			}
		}
	}
	if want := map[string]string{"agent-a": "2026-12-20"}; !reflect.DeepEqual(fired, want) {
		t.Fatalf("first alarm per agent = %v, want %v", fired, want)
	}
	// The remembered drop is job state: the metrics endpoint must not list it.
	points, err := f.svc.Queries.ListMetricPoints(context.Background(), db.ListMetricPointsParams{
		WorkspaceID: util.MustParseUUID(f.WorkspaceID),
		Since:       pgtype.Date{Time: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Valid: true},
		Until:       pgtype.Date{Time: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), Valid: true},
	})
	if err != nil || len(points) != 0 {
		t.Fatalf("metric points = %v (err %v), want none", points, err)
	}
}

func TestCacheAlarmOneMessagePerDrop(t *testing.T) {
	f := newCacheAlarmFixture(t)
	agent := f.agent(t, "drops", f.ownerID)
	want := func(day string, n int) {
		t.Helper()
		f.check(t, day)
		if got := f.alarms(t, f.ownerID, agent); got != n {
			t.Fatalf("after %s: %d messages, want %d", day, got, n)
		}
	}
	// Under 5M tokens never alarms.
	f.usage(t, agent, "2026-11-01", "claude", 4_999_999, 0, 0)
	want("2026-11-01", 0)
	f.usage(t, agent, "2026-11-02", "claude", 5_000_000, 0, 0)
	want("2026-11-02", 1)
	want("2026-11-02", 1) // a retried run adds nothing
	// Deleting the message does not bring it back for the same drop.
	f.Exec(t, `DELETE FROM inbox_item WHERE workspace_id = $1`, f.WorkspaceID)
	f.usage(t, agent, "2026-11-03", "claude", 5_000_000, 0, 0)
	want("2026-11-03", 0)
	// A healthy day too small to judge does not end the drop.
	f.usage(t, agent, "2026-11-04", "claude", 0, 1_000_000, 0)
	f.usage(t, agent, "2026-11-05", "claude", 5_000_000, 0, 0)
	want("2026-11-05", 0)
	// A healthy day at exactly 70% does, so the next drop is news again.
	f.usage(t, agent, "2026-11-06", "claude", 2_000_000, 7_000_000, 1_000_000)
	want("2026-11-06", 0)
	f.usage(t, agent, "2026-11-07", "claude", 5_000_000, 0, 0)
	want("2026-11-07", 1)
}

func TestCacheAlarmGoesToAdminsWhenAgentOwnerLeft(t *testing.T) {
	f := newCacheAlarmFixture(t)
	gone := f.User(t, "Gone", "cache-alarm-gone-"+uuid.NewString()[:8]+"@example.test")
	agent := f.agent(t, "orphan", gone)
	f.usage(t, agent, "2026-11-02", "claude", 5_000_000, 0, 0)
	f.check(t, "2026-11-02")
	if got := f.alarms(t, f.UserID, agent); got != 1 {
		t.Fatalf("admin messages = %d, want 1", got)
	}
}
