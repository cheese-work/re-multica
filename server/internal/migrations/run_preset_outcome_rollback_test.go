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

// Migration 990016 down keeps Eco quality history: it refuses while any
// outcome or stop, reset or not, exists, and drops both tables only when
// neither remains.
func TestRunPresetOutcomeRollbackKeepsQualityHistory(t *testing.T) {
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
	schema := "run_preset_outcome_down_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	applyMigrationFile(t, ctx, conn.Conn(), "990016_run_preset_eco_outcome.up.sql")
	applyMigrationFile(t, ctx, conn.Conn(), "990017_run_preset_eco_stop_active_idx.up.sql")
	if err := exec(`INSERT INTO agent_task_run_preset_outcome (cohort, issue_id, kind, task_id, workspace_id, recorded_by)
		VALUES ('c', gen_random_uuid(), 'decision', gen_random_uuid(), gen_random_uuid(), gen_random_uuid());
		INSERT INTO run_preset_eco_stop (cohort, workspace_id, reason, reset_by, reset_at)
		VALUES ('c', gen_random_uuid(), 'first_pass_below_floor', gen_random_uuid(), now());`); err != nil {
		t.Fatalf("insert history: %v", err)
	}
	if err := exec(`INSERT INTO run_preset_eco_stop (cohort, workspace_id, reason)
		VALUES ('c', gen_random_uuid(), 'r'), ('c', gen_random_uuid(), 'r')`); err == nil {
		t.Fatal("a cohort held two active stops")
	}
	applyMigrationFile(t, ctx, conn.Conn(), "990017_run_preset_eco_stop_active_idx.down.sql")
	down := readMigrationFile(t, "990016_run_preset_eco_outcome.down.sql")
	tables := func() int {
		var n int
		if err := conn.QueryRow(ctx, `SELECT (to_regclass('agent_task_run_preset_outcome') IS NOT NULL)::int + (to_regclass('run_preset_eco_stop') IS NOT NULL)::int`).Scan(&n); err != nil {
			t.Fatalf("check tables: %v", err)
		}
		return n
	}
	for _, clear := range []string{`DELETE FROM agent_task_run_preset_outcome`, `DELETE FROM run_preset_eco_stop`} {
		if err := exec(down); err == nil || !strings.Contains(err.Error(), "cannot roll back run preset outcomes") || tables() != 2 {
			t.Fatalf("down with history: %v, %d tables kept", err, tables())
		}
		if err := exec(clear); err != nil {
			t.Fatal(err)
		}
	}
	applyMigrationFile(t, ctx, conn.Conn(), "990016_run_preset_eco_outcome.down.sql")
	if tables() != 0 {
		t.Fatal("down left a table with nothing to keep")
	}
}
