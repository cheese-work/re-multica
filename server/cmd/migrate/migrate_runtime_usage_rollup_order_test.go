package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestRuntimeUsageRollupMigrationOrder(t *testing.T) {
	const original = "990033_retain_pending_runtime_usage"
	const repair = "990129_restore_runtime_usage_rollup"

	ctx := t.Context()
	readDefinition := func(pool *pgxpool.Pool) string {
		t.Helper()
		var definition string
		err := pool.QueryRow(ctx, `SELECT prosrc FROM pg_proc
			WHERE oid = 'rollup_task_usage_hourly_batch(timestamptz,timestamptz,integer)'::regprocedure
		`).Scan(&definition)
		if err != nil {
			t.Fatal(err)
		}
		return definition
	}

	upgraded, upgrade := newTaskUsageRollupSchema(t, ctx)
	upgrade("up", original)
	beforeUpgrade := readDefinition(upgraded)
	upgrade("up", taskUsageHourlyRecomputes...)
	if got := readDefinition(upgraded); strings.Contains(got, "task_usage_runtime") {
		t.Fatal("negative control: upstream migration did not overwrite the fork function")
	}
	execAll(t, ctx, upgraded,
		`INSERT INTO agent (id, workspace_id, name, runtime_mode)
		 VALUES (md5('agent')::uuid, md5('workspace')::uuid, 'usage agent', 'local')`,
		`INSERT INTO agent_task_queue (id, agent_id, runtime_id, status, completed_at)
		 VALUES (md5('task')::uuid, md5('agent')::uuid, md5('runtime')::uuid, 'completed', now())`,
		`INSERT INTO task_usage (task_id, provider, model, input_tokens, created_at)
		 VALUES (md5('task')::uuid, 'fixture', 'fixture', 700, '2021-03-14 01:00:00Z')`,
		`UPDATE agent_task_queue SET runtime_id = NULL WHERE id = md5('task')::uuid`,
		`UPDATE task_usage SET updated_at = created_at WHERE task_id = md5('task')::uuid`,
	)
	upgrade("up", repair)
	checkQueueDrain(t, ctx, upgraded)

	fresh, install := newTaskUsageRollupSchema(t, ctx)
	install("up", taskUsageHourlyRecomputes...)
	install("up", original, repair)
	if readDefinition(upgraded) != readDefinition(fresh) {
		t.Fatal("fresh install and upgrade retained different rollup definitions")
	}

	upgrade("down", repair)
	if readDefinition(upgraded) != beforeUpgrade {
		t.Fatal("down migration did not restore the previous fork definition")
	}
	execAll(t, ctx, upgraded, `UPDATE task_usage SET input_tokens = 701 WHERE task_id = md5('task')::uuid`)
	var rows int64
	err := upgraded.QueryRow(ctx, `SELECT rollup_task_usage_hourly_batch('-infinity', 'infinity', 6)`).Scan(&rows)
	if err != nil || rows != 1 {
		t.Fatalf("run restored rollup: rows=%d, err=%v", rows, err)
	}
}

func checkQueueDrain(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	var rows int64
	// Empty discovery window, so only the migration's dirty keys can recover the usage.
	err := pool.QueryRow(ctx, `SELECT rollup_task_usage_hourly_batch(now() + interval '1 minute', now() + interval '1 minute', 6)`).Scan(&rows)
	if err != nil || rows != 1 {
		t.Fatalf("rollup from dirty keys: rows=%d, err=%v", rows, err)
	}
	var tokens int64
	err = pool.QueryRow(ctx, `SELECT input_tokens FROM task_usage_hourly WHERE runtime_id = md5('runtime')::uuid`).Scan(&tokens)
	if err != nil || tokens != 700 {
		t.Fatalf("retained runtime usage: tokens=%d, err=%v", tokens, err)
	}
}
