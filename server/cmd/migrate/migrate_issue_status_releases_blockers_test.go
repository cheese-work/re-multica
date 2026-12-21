package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// RC-312: a wait whose last open blocker already sat in merged before 990006
// saw no status change, so nothing would re-arm it. The migration arms those
// pending waits and leaves consumed, still-blocked and previously released
// (parked-disarmed) waits alone. Rolling back restores the done/closed rule.
func TestIssueStatusReleasesBlockersMigrationArmsPendingWaits(t *testing.T) {
	t.Parallel()
	adminPool := openTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	schema := fmt.Sprintf("releases_blockers_%d_%d", time.Now().UnixNano(), rand.Uint32())
	if _, err := adminPool.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := adminPool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+pgx.Identifier{schema}.Sanitize()+" CASCADE"); err != nil {
			t.Logf("drop schema %s: %v", schema, err)
		}
	})
	pool := openTestPoolWithSearchPath(t, schema)

	const ws = "00000000-0000-0000-0000-0000000000aa"
	id := func(n int) string { return fmt.Sprintf("00000000-0000-0000-0000-%012d", n) }
	for _, statement := range []string{
		`CREATE TABLE issue (id UUID PRIMARY KEY, workspace_id UUID NOT NULL, status TEXT NOT NULL)`,
		`CREATE TABLE issue_blocker (workspace_id UUID NOT NULL, issue_id UUID NOT NULL, blocker_issue_id UUID NOT NULL)`,
		`CREATE TABLE issue_status (workspace_id UUID NOT NULL, key TEXT NOT NULL, category TEXT NOT NULL)`,
		`CREATE TABLE issue_wakeup (id UUID PRIMARY KEY, workspace_id UUID NOT NULL, issue_id UUID NOT NULL,
			system_rule TEXT, enabled BOOLEAN NOT NULL, condition_state TEXT NOT NULL, next_fire_at TIMESTAMPTZ)`,
		`CREATE VIEW effective_issue_blocker AS
			SELECT workspace_id, issue_id, blocker_issue_id, 'manual'::text AS via FROM issue_blocker`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("fixture: %v\n%s", err, statement)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO issue_status VALUES ($1,'merged','started'), ($1,'in_progress','started'), ($1,'done','done')`, ws); err != nil {
		t.Fatal(err)
	}
	// Blockers 1 (merged), 2 (in_progress), 3 (done).
	if _, err := pool.Exec(ctx, `INSERT INTO issue VALUES ($2,$1,'merged'), ($3,$1,'in_progress'), ($4,$1,'done')`, ws, id(1), id(2), id(3)); err != nil {
		t.Fatal(err)
	}
	waits := []struct {
		name     string
		issue    int
		blockers []int
		state    string
		wantArm  bool
	}{
		{"pending behind merged", 10, []int{1}, "", true},
		{"already consumed", 11, []int{1}, "ready", false},
		{"still blocked", 12, []int{1, 2}, "", false},
		{"released before the upgrade", 13, []int{3}, "", false},
	}
	for _, w := range waits {
		if _, err := pool.Exec(ctx, `INSERT INTO issue VALUES ($2,$1,'todo')`, ws, id(w.issue)); err != nil {
			t.Fatal(err)
		}
		for _, b := range w.blockers {
			if _, err := pool.Exec(ctx, `INSERT INTO issue_blocker VALUES ($1,$2,$3)`, ws, id(w.issue), id(b)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := pool.Exec(ctx, `INSERT INTO issue_wakeup VALUES ($3,$1,$2,'blockers_done',true,$4,NULL)`, ws, id(w.issue), id(w.issue+100), w.state); err != nil {
			t.Fatal(err)
		}
	}

	const version = "990006_issue_status_releases_blockers"
	options := runOptions{
		Direction:             "up",
		SchemaMigrationsTable: schema + ".schema_migrations",
		AdvisoryLockKey:       int64(rand.Uint64()&0x7fffffffffffffff) | 1,
		Hooks:                 hooksForDirection("up"),
		Files:                 realMigrationFiles(t, []string{version}, "up"),
	}
	if err := runMigrations(ctx, pool, options); err != nil {
		t.Fatalf("apply %s: %v", version, err)
	}
	for _, w := range waits {
		var armed bool
		if err := pool.QueryRow(ctx, `SELECT next_fire_at IS NOT NULL FROM issue_wakeup WHERE issue_id=$1`, id(w.issue)).Scan(&armed); err != nil {
			t.Fatal(err)
		}
		if armed != w.wantArm {
			t.Errorf("%s: armed = %v, want %v", w.name, armed, w.wantArm)
		}
	}
	var blocked bool
	if err := pool.QueryRow(ctx, `SELECT issue_has_open_blockers($1,$2)`, ws, id(10)).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if blocked {
		t.Fatal("a merged blocker still blocks after the upgrade")
	}

	options.Direction = "down"
	options.Hooks = hooksForDirection("down")
	options.Files = realMigrationFiles(t, []string{version}, "down")
	if err := runMigrations(ctx, pool, options); err != nil {
		t.Fatalf("roll back %s: %v", version, err)
	}
	if err := pool.QueryRow(ctx, `SELECT issue_has_open_blockers($1,$2)`, ws, id(10)).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if !blocked {
		t.Fatal("rollback left merged releasing blockers")
	}
	var columns int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema=$1 AND table_name='issue_status' AND column_name='releases_blockers'`, schema).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 0 {
		t.Fatal("rollback kept issue_status.releases_blockers")
	}
}
