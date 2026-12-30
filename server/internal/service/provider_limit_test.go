package service

import (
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
		f.wantAt(2, "both limited")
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
