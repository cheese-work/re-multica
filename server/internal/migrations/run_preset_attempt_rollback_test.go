package migrations

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Rolling back run preset claims must not let reserved work run on other
// settings or lose claim receipts: a reserved task starts only with the
// attempt frozen for its claim, and migration 990004 down refuses while any
// receipt or pending reserved task exists.
func TestRunPresetAttemptRollbackFencesPendingWorkAndKeepsReceipts(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("integration test requires Postgres at DATABASE_URL")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect to Postgres: %v", err)
	}
	defer pool.Close()
	schema := "run_preset_down_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quotedSchema := pgx.Identifier{schema}.Sanitize()
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP SCHEMA "+quotedSchema+" CASCADE") })
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire connection: %v", err)
	}
	defer conn.Release()
	exec := func(sql string, args ...any) error {
		_, err := conn.Exec(ctx, sql, args...)
		return err
	}
	if err := exec(`SELECT set_config('search_path', $1, false)`, schema); err != nil {
		t.Fatalf("set search path: %v", err)
	}
	if err := exec(`
		CREATE TABLE agent_task_queue (id UUID PRIMARY KEY, status TEXT NOT NULL, dispatched_at TIMESTAMPTZ, started_at TIMESTAMPTZ);
		CREATE TABLE agent_task_run_preset (task_id UUID PRIMARY KEY);
		INSERT INTO agent_task_queue (id, status, dispatched_at) VALUES
			('11111111-1111-1111-1111-111111111111', 'dispatched', '2026-12-21 10:00:00+00'),
			('22222222-2222-2222-2222-222222222222', 'dispatched', '2026-12-21 10:00:00+00'),
			('33333333-3333-3333-3333-333333333333', 'dispatched', '2026-12-21 10:00:00+00');
		INSERT INTO agent_task_run_preset (task_id) VALUES
			('11111111-1111-1111-1111-111111111111'), ('22222222-2222-2222-2222-222222222222');
	`); err != nil {
		t.Fatalf("create fixture: %v", err)
	}
	applyMigrationFile(t, ctx, conn.Conn(), "990004_agent_task_run_preset_attempt.up.sql")
	// Task 1 was frozen for its claim. Task 2 is reserved but was claimed
	// without the check, as a reverted server would. Task 3 is unreserved.
	if err := exec(`INSERT INTO agent_task_run_preset_attempt (task_id, dispatched_at, workspace_id, runtime_id, tier, model, effort,
		servers, limits, launch_digest, policy_revision, preset_revision, consumes_budget)
		VALUES ('11111111-1111-1111-1111-111111111111', '2026-12-21 10:00:00+00', gen_random_uuid(), gen_random_uuid(),
		'balanced', 'normal', 'medium', '[]', '{}', 'd', 'p1', 'balanced-v1', true)`); err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	start := func(id string) error {
		return exec(`UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1`, id)
	}
	if err := start("22222222-2222-2222-2222-222222222222"); err == nil {
		t.Fatal("reserved task without a frozen attempt started")
	}
	if err := start("11111111-1111-1111-1111-111111111111"); err != nil {
		t.Fatalf("frozen task: %v", err)
	}
	if err := start("33333333-3333-3333-3333-333333333333"); err != nil {
		t.Fatalf("unreserved task: %v", err)
	}

	down := readMigrationFile(t, "990004_agent_task_run_preset_attempt.down.sql")
	tableExists := func() bool {
		var ok bool
		if err := conn.QueryRow(ctx, `SELECT to_regclass('agent_task_run_preset_attempt') IS NOT NULL`).Scan(&ok); err != nil {
			t.Fatalf("check table: %v", err)
		}
		return ok
	}
	if err := exec(down); err == nil || !strings.Contains(err.Error(), "cannot roll back run preset attempts") || !tableExists() {
		t.Fatalf("down with a receipt and a pending reserved task: %v, table kept %v", err, tableExists())
	}
	if err := exec(`DELETE FROM agent_task_run_preset_attempt`); err != nil {
		t.Fatal(err)
	}
	if err := exec(down); err == nil || !tableExists() {
		t.Fatalf("down with a pending reserved task: %v, table kept %v", err, tableExists())
	}
	if err := exec(`UPDATE agent_task_queue SET status = 'failed' WHERE id = '22222222-2222-2222-2222-222222222222'`); err != nil {
		t.Fatal(err)
	}
	applyMigrationFile(t, ctx, conn.Conn(), "990004_agent_task_run_preset_attempt.down.sql")
	if tableExists() {
		t.Fatal("down left the attempt table with nothing to keep")
	}
	if err := exec(`UPDATE agent_task_queue SET started_at = NULL, status = 'dispatched' WHERE id = '22222222-2222-2222-2222-222222222222'`); err != nil {
		t.Fatal(err)
	}
	if err := start("22222222-2222-2222-2222-222222222222"); err != nil {
		t.Fatalf("start after the guard was removed: %v", err)
	}
}
