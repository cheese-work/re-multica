package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/runtimepool"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type runtimePoolFixture struct {
	q                      *db.Queries
	tx                     pgx.Tx
	workspaceID, owner     pgtype.UUID
	agent                  db.Agent
	home, build, deployRun pgtype.UUID
}

// newRuntimePoolFixture seeds, inside a rolled-back transaction, one agent
// bound to a home runtime plus a build runtime and a deploy-only runtime, all
// owned by the agent's owner.
func newRuntimePoolFixture(t *testing.T) runtimePoolFixture {
	t.Helper()
	ctx := t.Context()
	tx, err := sharedTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	f := runtimePoolFixture{q: db.New(tx), tx: tx}
	if err := tx.QueryRow(ctx, `INSERT INTO workspace (name, slug) VALUES ('runtime pool', 'runtime-pool-' || gen_random_uuid()) RETURNING id`).Scan(&f.workspaceID); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO "user" (name, email) VALUES ('pool owner', 'pool-owner-' || gen_random_uuid() || '@multica.test') RETURNING id`).Scan(&f.owner); err != nil {
		t.Fatal(err)
	}
	f.home = f.runtime(t, "home", 1)
	f.build = f.runtime(t, "build", 2)
	f.deployRun = f.runtime(t, "deploy", 1)
	var agentID pgtype.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO agent (workspace_id, name, runtime_mode, runtime_id, owner_id) VALUES ($1, 'pooled', 'local', $2, $3) RETURNING id`, f.workspaceID, f.home, f.owner).Scan(&agentID); err != nil {
		t.Fatal(err)
	}
	if f.agent, err = f.q.GetAgent(ctx, agentID); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f runtimePoolFixture) runtime(t *testing.T, name string, maxConcurrent int) pgtype.UUID {
	t.Helper()
	var id pgtype.UUID
	if err := f.tx.QueryRow(t.Context(), `
		INSERT INTO agent_runtime (workspace_id, name, runtime_mode, provider, status, last_seen_at, max_concurrent_tasks, owner_id)
		VALUES ($1, $2, 'local', 'claude', 'online', now(), $3, $4) RETURNING id`,
		f.workspaceID, name, maxConcurrent, f.owner).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f runtimePoolFixture) grant(t *testing.T, runtimeID pgtype.UUID, granted, exclusive []string) {
	t.Helper()
	if _, err := f.q.UpsertAgentRuntimePoolMember(t.Context(), db.UpsertAgentRuntimePoolMemberParams{
		AgentID: f.agent.ID, RuntimeID: runtimeID, GrantedTags: granted, ExclusiveTags: exclusive,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f runtimePoolFixture) resolve(t *testing.T, require ...string) (runtimepool.Decision, bool, error) {
	t.Helper()
	return ResolvePoolRuntime(t.Context(), f.q, f.agent, require, time.Now())
}

func TestResolvePoolRuntimeLeavesUnpooledAgentOnItsRuntime(t *testing.T) {
	f := newRuntimePoolFixture(t)
	if _, err := f.tx.Exec(t.Context(), `UPDATE agent_runtime SET status = 'offline' WHERE id = $1`, f.home); err != nil {
		t.Fatal(err)
	}
	d, pooled, err := f.resolve(t)
	if err != nil || pooled || d.RuntimeID != f.home || d.Reason != runtimepool.ReasonHome {
		t.Fatalf("got %v pooled=%v reason=%q err=%v; want home runtime, unpooled", d.RuntimeID, pooled, d.Reason, err)
	}
}

func TestResolvePoolRuntimeFailsOverAcrossRegisteredRuntimes(t *testing.T) {
	f := newRuntimePoolFixture(t)
	f.grant(t, f.home, []string{"role:fast"}, nil)
	f.grant(t, f.build, []string{"role:build"}, nil)

	if d, pooled, err := f.resolve(t); err != nil || !pooled || d.RuntimeID != f.home {
		t.Fatalf("healthy home: got %v pooled=%v err=%v", d.RuntimeID, pooled, err)
	}

	// Fill the home runtime's only slot with a dispatched task.
	if _, err := f.tx.Exec(t.Context(), `INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority) VALUES ($1, $2, 'dispatched', 1)`, f.agent.ID, f.home); err != nil {
		t.Fatal(err)
	}
	if d, _, err := f.resolve(t); err != nil || d.RuntimeID != f.build || d.Reason != runtimepool.ReasonHomeFull {
		t.Fatalf("full home: got %v reason=%q err=%v", d.RuntimeID, d.Reason, err)
	}

	if _, err := f.tx.Exec(t.Context(), `UPDATE agent_runtime SET last_seen_at = now() - interval '10 minutes' WHERE id = $1`, f.home); err != nil {
		t.Fatal(err)
	}
	if d, _, err := f.resolve(t); err != nil || d.RuntimeID != f.build || d.Reason != runtimepool.ReasonHomeOffline {
		t.Fatalf("stale home: got %v reason=%q err=%v", d.RuntimeID, d.Reason, err)
	}
}

func TestResolvePoolRuntimeKeepsBuildsOffDeployOnlyRuntime(t *testing.T) {
	f := newRuntimePoolFixture(t)
	f.grant(t, f.home, []string{"role:fast"}, nil)
	f.grant(t, f.deployRun, []string{"role:deploy", "role:build"}, []string{"role:deploy"})
	if _, err := f.tx.Exec(t.Context(), `UPDATE agent_runtime SET status = 'offline' WHERE id = $1`, f.home); err != nil {
		t.Fatal(err)
	}
	if d, _, err := f.resolve(t, "role:build"); !errors.Is(err, runtimepool.ErrNoEligibleRuntime) {
		t.Fatalf("build task routed to %v (err %v), want hold", d.RuntimeID, err)
	}
	if d, _, err := f.resolve(t); !errors.Is(err, runtimepool.ErrNoEligibleRuntime) {
		t.Fatalf("general task fell back to %v (err %v), want hold", d.RuntimeID, err)
	}
	if d, _, err := f.resolve(t, "role:deploy"); err != nil || d.RuntimeID != f.deployRun {
		t.Fatalf("deploy task: got %v err=%v", d.RuntimeID, err)
	}
}

func TestUpsertAgentRuntimePoolMemberRejectsAnotherWorkspacesRuntime(t *testing.T) {
	f := newRuntimePoolFixture(t)
	var otherWorkspace, foreign pgtype.UUID
	if err := f.tx.QueryRow(t.Context(), `INSERT INTO workspace (name, slug) VALUES ('other', 'runtime-pool-other-' || gen_random_uuid()) RETURNING id`).Scan(&otherWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := f.tx.QueryRow(t.Context(), `
		INSERT INTO agent_runtime (workspace_id, name, runtime_mode, provider, status, last_seen_at)
		VALUES ($1, 'foreign', 'local', 'claude', 'online', now()) RETURNING id`, otherWorkspace).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	_, err := f.q.UpsertAgentRuntimePoolMember(t.Context(), db.UpsertAgentRuntimePoolMemberParams{
		AgentID: f.agent.ID, RuntimeID: foreign, GrantedTags: []string{"role:fast"}, ExclusiveTags: []string{},
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-workspace grant err = %v, want pgx.ErrNoRows", err)
	}
}

func TestWorkspaceTeardownDeletesRuntimePoolMembers(t *testing.T) {
	f := newRuntimePoolFixture(t)
	f.grant(t, f.home, []string{"role:fast"}, nil)
	f.grant(t, f.build, []string{"role:build"}, nil)
	if err := f.q.DeleteWorkspaceLeafData(t.Context(), f.workspaceID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := f.tx.QueryRow(t.Context(), `SELECT count(*) FROM agent_runtime_pool_member WHERE workspace_id = $1`, f.workspaceID).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d pool rows survived workspace teardown", left)
	}
}

func TestResolvePoolRuntimeSkipsPrivatePeerNoLongerSharedWithAgentOwner(t *testing.T) {
	f := newRuntimePoolFixture(t)
	ctx := t.Context()
	var agentOwner, peerOwner pgtype.UUID
	for _, u := range []*pgtype.UUID{&agentOwner, &peerOwner} {
		if err := f.tx.QueryRow(ctx, `INSERT INTO "user" (name, email) VALUES ('pool user', 'pool-' || gen_random_uuid() || '@multica.test') RETURNING id`).Scan(u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.tx.Exec(ctx, `UPDATE agent SET owner_id = $2 WHERE id = $1`, f.agent.ID, agentOwner); err != nil {
		t.Fatal(err)
	}
	f.agent.OwnerID = agentOwner
	if _, err := f.tx.Exec(ctx, `UPDATE agent_runtime SET status = 'offline' WHERE id = $1`, f.home); err != nil {
		t.Fatal(err)
	}
	if _, err := f.tx.Exec(ctx, `UPDATE agent_runtime SET visibility = 'private', owner_id = $2, shared_with = ARRAY[$3::uuid] WHERE id = $1`, f.build, peerOwner, agentOwner); err != nil {
		t.Fatal(err)
	}
	f.grant(t, f.home, []string{"role:fast"}, nil)
	f.grant(t, f.build, []string{"role:build"}, nil)
	if d, _, err := f.resolve(t); err != nil || d.RuntimeID != f.build {
		t.Fatalf("shared private peer: got %v err=%v, want the peer", d.RuntimeID, err)
	}
	if _, err := f.tx.Exec(ctx, `UPDATE agent_runtime SET shared_with = '{}' WHERE id = $1`, f.build); err != nil {
		t.Fatal(err)
	}
	if d, _, err := f.resolve(t); !errors.Is(err, runtimepool.ErrNoEligibleRuntime) {
		t.Fatalf("unshared private peer: got %v err=%v, want hold", d.RuntimeID, err)
	}
}

func TestResolvePoolRuntimeHoldsWhenGrantedRuntimeIsGone(t *testing.T) {
	f := newRuntimePoolFixture(t)
	f.grant(t, f.build, []string{"role:build"}, nil)
	if _, err := f.tx.Exec(t.Context(), `DELETE FROM agent_runtime WHERE id = $1`, f.build); err != nil {
		t.Fatal(err)
	}
	d, pooled, err := f.resolve(t, "role:build")
	if !pooled || !errors.Is(err, runtimepool.ErrNoEligibleRuntime) {
		t.Fatalf("got %v pooled=%v err=%v; want pooled hold, never the ungranted home", d.RuntimeID, pooled, err)
	}
}

func TestResolvePoolRuntimeSkipsOwnerlessRuntime(t *testing.T) {
	for _, visibility := range []string{"private", "public"} {
		t.Run(visibility, func(t *testing.T) {
			f := newRuntimePoolFixture(t)
			ctx := t.Context()
			f.grant(t, f.home, []string{"role:build"}, nil)
			f.grant(t, f.build, []string{"role:build"}, nil)
			// Delivery refuses a runtime with no owner, so selection must too.
			if _, err := f.tx.Exec(ctx, `UPDATE agent_runtime SET owner_id = NULL, shared_with = '{}', visibility = $2 WHERE id = $1`, f.build, visibility); err != nil {
				t.Fatal(err)
			}
			if _, err := f.tx.Exec(ctx, `INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority) VALUES ($1, $2, 'dispatched', 1)`, f.agent.ID, f.home); err != nil {
				t.Fatal(err)
			}
			if d, _, err := f.resolve(t, "role:build"); !errors.Is(err, runtimepool.ErrNoEligibleRuntime) {
				t.Fatalf("ownerless peer selected: got %v err=%v, want hold", d.RuntimeID, err)
			}
			// Another owned, eligible peer wins instead.
			f.grant(t, f.deployRun, []string{"role:build"}, nil)
			if d, _, err := f.resolve(t, "role:build"); err != nil || d.RuntimeID != f.deployRun {
				t.Fatalf("got %v err=%v, want the owned peer", d.RuntimeID, err)
			}
		})
	}
}
