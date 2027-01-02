package service

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (f *fallbackFixture) limit(provider, mode string, until time.Time) {
	f.exec(`UPDATE workspace SET settings=jsonb_set(settings,ARRAY['provider_limits'],COALESCE(settings->'provider_limits','{}') || jsonb_build_object('enabled',true,$2::text,jsonb_build_object('mode',$3::text,'reason','test','until',$4::timestamptz))) WHERE id=$1`, f.fx.WorkspaceID, provider, mode, until)
}

func TestProviderLimitMove(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.limit("claude", "saver", f.now.Add(time.Hour))
	f.sweep(time.Second)
	f.wantAt(2, "saver without failure")
	f.limit("codex", "stop", f.now.Add(time.Hour))
	for range 3 {
		f.sweep(time.Minute)
		f.wantAt(0, "priority work can run on the alternate saver without flapping")
	}
}

func TestProviderLimitMoveArgsAndStart(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.exec(`UPDATE agent SET custom_args = '["--source"]' WHERE id = $1`, f.agentID)
	id := f.queue("queued", nil)
	f.limit("claude", "saver", f.now.Add(time.Hour))
	f.sweep(time.Second)
	f.wantAt(2, "provider limit")
	task, err := f.svc.ClaimTaskForRuntime(t.Context(), util.MustParseUUID(f.runtimes[2]))
	if err != nil || task == nil || util.UUIDToString(task.ID) != id {
		t.Fatalf("destination did not claim the moved task: %v", err)
	}
	agent, err := f.svc.Queries.GetAgent(t.Context(), task.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	if json.Unmarshal(agent.CustomArgs, &args) != nil || len(args) != 1 || args[0] != "--entry=2" {
		t.Fatal("provider move did not restore the destination arguments")
	}
	f.limit("codex", "stop", f.now.Add(time.Hour))
	_, err = f.svc.StartTaskForClaim(t.Context(), db.LockAgentTaskStartClaimParams{ID: task.ID, RuntimeID: task.RuntimeID, DispatchedAt: task.DispatchedAt})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("start after destination stop: %v", err)
	}
	f.wantIdle(t)
	f.limit("codex", "normal", f.now.Add(time.Hour))
	if f.claimOn(2) != id || f.claimOn(2) != "" {
		t.Fatal("expected a single retry on the destination")
	}
}

func TestProviderLimitRace(t *testing.T) {
	f := newFallbackFixture(t, true)
	id := f.queue("queued", nil)
	task, err := f.svc.ClaimTaskForRuntime(t.Context(), util.MustParseUUID(f.runtimes[0]))
	if err != nil || task == nil {
		t.Fatal(err)
	}
	f.limit("claude", "stop", f.now.Add(time.Hour))
	for range 2 {
		_, err = f.svc.StartTaskForClaim(t.Context(), db.LockAgentTaskStartClaimParams{ID: task.ID, RuntimeID: task.RuntimeID, DispatchedAt: task.DispatchedAt})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("start: %v", err)
		}
	}
	f.wantIdle(t)
	if f.claimOn(0) != "" {
		t.Fatal("claimed during stop")
	}
	f.limit("claude", "stop", f.now.Add(-time.Minute))
	if f.claimOn(0) != id || f.claimOn(0) != "" {
		t.Fatal("expected single requeue")
	}
}

func TestProviderLimitMixed(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.limit("claude", "saver", f.now.Add(time.Hour))
	low := f.queue("queued", testutil.Cols{"priority": 1})
	for _, cols := range []testutil.Cols{{"priority": 4}, {"priority": 3}, {"originator_source": "direct_human"}, {"workflow_step": "agent_review"}} {
		id := f.queue("queued", cols)
		if f.claimOn(0) != id {
			t.Fatal(cols)
		}
	}
	if f.claimOn(0) != "" {
		t.Fatal("low admitted")
	}
	f.limit("claude", "saver", f.now.Add(-time.Second))
	if f.claimOn(0) != low {
		t.Fatal("expired hold")
	}
}

func TestProviderLimitLegacyAndRunning(t *testing.T) {
	f := newFallbackFixture(t, true)
	running := f.queue("queued", nil)
	if f.claimOn(0) != running {
		t.Fatal("claim")
	}
	if _, err := f.svc.StartTask(t.Context(), util.MustParseUUID(running)); err != nil {
		t.Fatal(err)
	}
	pending := f.queue("queued", nil)
	if f.claimOn(0) != pending {
		t.Fatal("claim")
	}
	f.limit("claude", "stop", f.now.Add(time.Hour))
	if _, err := f.svc.StartTask(t.Context(), util.MustParseUUID(pending)); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	row, err := f.svc.Queries.GetAgentTask(t.Context(), util.MustParseUUID(running))
	if err != nil || row.Status != "running" {
		t.Fatal("running task interrupted", err)
	}
	// Generic settings updates cannot lift a human hold.
	if _, err := f.svc.Queries.UpdateWorkspace(t.Context(), db.UpdateWorkspaceParams{ID: util.MustParseUUID(f.fx.WorkspaceID), Settings: []byte(`{"provider_limits":{"enabled":false}}`)}); err != nil {
		t.Fatal(err)
	}
	rows, err := f.svc.Queries.ListProviderWaitReasons(t.Context(), []pgtype.UUID{util.MustParseUUID(pending)})
	if err != nil || len(rows) != 1 || rows[0].Reason != "test" || f.claimOn(0) != "" {
		t.Fatal(rows, err)
	}
	f.exec(`UPDATE workspace SET settings=jsonb_set(settings,'{provider_limits,enabled}','false') WHERE id=$1`, f.fx.WorkspaceID)
	if f.claimOn(0) != pending {
		t.Fatal("switch did not release queued run")
	}
}

func TestProviderLimitStableReturn(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.limit("claude", "saver", f.now.Add(time.Minute))
	f.sweep(time.Second)
	f.wantAt(2, "limited")
	f.sweep(time.Minute)
	f.sweep(9 * time.Minute)
	f.wantAt(2, "recovery wait")
	f.sweep(time.Minute)
	f.wantAt(0, "stable")
}

func TestProviderLimitOfflineToSaver(t *testing.T) {
	f := newFallbackFixture(t, true)
	urgent := f.queue("queued", testutil.Cols{"priority": 4})
	f.setOnline(0, false)
	f.setOnline(1, false)
	f.limit("codex", "saver", f.now.Add(time.Hour))
	f.sweep(time.Second)
	f.wantAt(2, "urgent still has a usable provider")
	if f.claimOn(2) != urgent {
		t.Fatal("urgent work stranded")
	}
}

func TestProviderLimitOccupiedSlot(t *testing.T) {
	f := newFallbackFixture(t, true)
	issue := f.fx.Issue(t, "shared")
	f.queue("queued", testutil.Cols{"issue_id": issue})
	task, err := f.svc.ClaimTaskForRuntime(t.Context(), util.MustParseUUID(f.runtimes[0]))
	if err != nil || task == nil {
		t.Fatal(err)
	}
	f.exec("UPDATE agent_task_queue SET status='waiting_local_directory' WHERE id=$1", task.ID)
	newer := f.queue("queued", testutil.Cols{"issue_id": issue})
	f.limit("claude", "stop", f.now.Add(time.Hour))
	_, err = f.svc.StartTaskForClaim(t.Context(), db.LockAgentTaskStartClaimParams{ID: task.ID, RuntimeID: task.RuntimeID, DispatchedAt: task.DispatchedAt})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("refusal: %v", err)
	}
	row, err := f.svc.Queries.GetAgentTask(t.Context(), task.ID)
	if err != nil || row.Status != "deferred" || row.DispatchedAt.Valid || row.StartedAt.Valid || !row.FireAt.Valid {
		t.Fatal("expected deferred", row.Status, err)
	}
	next, err := f.svc.Queries.GetAgentTask(t.Context(), util.MustParseUUID(newer))
	if err != nil || next.Status != "queued" {
		t.Fatal("lost successor", err)
	}
	f.wantIdle(t)
}

func (f *fallbackFixture) wantIdle(t *testing.T) {
	t.Helper()
	var status string
	if err := f.pool.QueryRow(t.Context(), "SELECT status FROM agent WHERE id=$1", f.agentID).Scan(&status); err != nil || status == "working" {
		t.Fatal(status, err)
	}
}

func TestProviderLimitPolicyInterleaving(t *testing.T) {
	f := newFallbackFixture(t, true)
	ctx := t.Context()
	writer, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	reader, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(ctx)
	if _, err = reader.Exec(ctx, "SET LOCAL lock_timeout='500ms'"); err != nil {
		t.Fatal(err)
	}
	q := db.New(writer)
	ws := util.MustParseUUID(f.fx.WorkspaceID)
	if _, err = q.IncrementIssueCounter(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if err = db.New(reader).LockProviderPolicy(ctx, util.MustParseUUID(f.runtimes[0])); err != nil {
		t.Fatal("issue numbering blocked admission", err)
	}
	if _, err = writer.Exec(ctx, "SET LOCAL lock_timeout='200ms'"); err != nil {
		t.Fatal(err)
	}
	_, err = q.ApplyApprovedWorkspaceSettings(ctx, db.ApplyApprovedWorkspaceSettingsParams{ID: ws, Settings: []byte(`{"provider_limits":{"enabled":false}}`)})
	if !IsLockNotAvailable(err) {
		t.Fatal("policy writer must wait for admission", err)
	}
}

func TestProviderLimitSpilledRun(t *testing.T) {
	f := newFallbackFixture(t, true)
	enableCapacitySpill(f)
	id := f.queue("queued", nil)
	if err := f.svc.ObserveRuntimeCapacity(t.Context(), capacitySpillReports(f)); err != nil {
		t.Fatal(err)
	}
	f.limit("claude", "stop", f.now.Add(time.Hour))
	if got := f.claimOn(1); got != "" {
		t.Fatalf("spilled task claimed during stop: %s", got)
	}
	f.limit("claude", "normal", f.now.Add(time.Hour))
	if got := f.claimOn(1); got != id {
		t.Fatalf("expected %s after release, got %s", id, got)
	}
}

func TestProviderLimitSaverReturn(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.setOnline(0, false)
	f.setOnline(1, false)
	f.limit("codex", "saver", f.now.Add(time.Hour))
	f.sweep(time.Second)
	f.wantAt(2, "only saver available")

	f.setOnline(0, true)
	f.sweep(time.Minute)
	f.wantAt(2, "brief recovery")
	f.setOnline(0, false)
	f.sweep(time.Minute)
	f.setOnline(0, true)
	f.sweep(time.Minute)
	f.sweep(9 * time.Minute)
	f.wantAt(2, "flap resets the wait")
	f.sweep(time.Minute)
	f.wantAt(0, "preferred runtime stable for ten minutes")
}
