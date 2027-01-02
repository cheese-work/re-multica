package service

import (
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

func TestProviderBrakeDecemberReplay(t *testing.T) {
	for _, scenario := range []struct {
		provider       string
		source, target int
		moving, parked []string
	}{
		{"claude", 0, 2, []string{"DevPool", "Producto", "Designer"}, []string{"Captain Lead", "SysAdminus"}},
		{"codex", 2, 0, []string{"DevPool", "Producto", "Designer"}, []string{"ReviewMan"}},
	} {
		t.Run(scenario.provider, func(t *testing.T) {
			t.Setenv("MULTICA_CONFIG_WRITE_MODE", "off")
			f := newFallbackFixture(t, true)
			ctx, ws := t.Context(), util.MustParseUUID(f.fx.WorkspaceID)
			f.exec("UPDATE agent SET archived_at=now() WHERE id=$1", f.agentID)
			queue := func(agent, rt string) string {
				f.agentID = agent
				return f.queue("queued", testutil.Cols{"runtime_id": rt, "priority": 4})
			}
			expected := map[string]string{}
			for _, name := range scenario.moving {
				agent := f.fx.Agent(t, name, f.runtimes[scenario.source], testutil.Cols{"owner_id": f.fx.UserID})
				for position, runtime := range []int{scenario.source, scenario.target} {
					f.exec(`INSERT INTO agent_runtime_pool_member(agent_id, runtime_id, workspace_id, position, authorized_by)
                        VALUES($1,$2,$3,$4,$5)`, agent, f.runtimes[runtime], f.fx.WorkspaceID, position, f.fx.UserID)
				}
				expected[queue(agent, f.runtimes[scenario.source])] = f.runtimes[scenario.target]
			}
			var parkedTasks, parkedIDs []string
			for _, name := range scenario.parked {
				agent := f.fx.Agent(t, name, f.runtimes[scenario.source], testutil.Cols{"owner_id": f.fx.UserID})
				parkedTasks = append(parkedTasks, queue(agent, f.runtimes[scenario.source]))
				parkedIDs = append(parkedIDs, agent)
				f.fx.Insert(t, "autopilot", testutil.Cols{
					"workspace_id": f.fx.WorkspaceID, "title": name + " schedule",
					"assignee_type": "agent", "assignee_id": agent,
					"status": "active", "execution_mode": "run_only",
					"created_by_type": "member", "created_by_id": f.fx.UserID,
				})
			}
			plan, err := f.svc.PlanProviderBrake(ctx, f.svc.Queries, ws, map[string]string{scenario.provider: "saver"}, projectaccess.Hidden{})
			if err != nil || len(plan.Impacts) != len(scenario.parked) {
				t.Fatalf("preflight: %+v, %v", plan, err)
			}
			for i, impact := range plan.Impacts {
				if impact.Name != scenario.parked[i] || impact.AgentID != parkedIDs[i] ||
					len(impact.Autopilots) != 1 || impact.Autopilots[0] != impact.Name+" schedule" {
					t.Fatalf("preflight impact %d: %+v", i, impact)
				}
			}
			f.limit(scenario.provider, "saver", f.now.Add(time.Hour))
			f.exec(`UPDATE workspace SET settings=jsonb_set(settings,ARRAY['provider_limits',$2::text,'hold_agents'],to_jsonb($3::text[])) WHERE id=$1`,
				ws, scenario.provider, plan.HoldAgents[scenario.provider])
			if got := f.claimOn(scenario.source); got != "" {
				t.Fatalf("urgent task escaped the source brake: %s", got)
			}
			if _, moved, err := f.svc.RunRuntimeFallback(ctx); err != nil || moved != len(scenario.moving) {
				t.Fatalf("sweep moved %d: %v", moved, err)
			}
			for range scenario.moving {
				id := f.claimOn(scenario.target)
				if expected[id] != f.runtimes[scenario.target] {
					t.Fatalf("unexpected task on the alternate: %q", id)
				}
				delete(expected, id)
			}
			for _, id := range parkedTasks {
				row, err := f.svc.Queries.GetAgentTask(ctx, util.MustParseUUID(id))
				if err != nil || row.Status != "queued" {
					t.Fatalf("parked task %s: %v, %v", id, row.Status, err)
				}
			}
			f.limit(scenario.provider, "saver", f.now.Add(-time.Minute))
			for range scenario.parked {
				id := f.claimOn(scenario.source)
				if id == "" {
					t.Fatal("parked task failed to resume after expiry")
				}
			}
			var cancelled int
			if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM agent_task_queue t JOIN agent a ON a.id=t.agent_id WHERE a.workspace_id=$1 AND t.status='cancelled'", ws).Scan(&cancelled); err != nil || cancelled != 0 {
				t.Fatalf("cancelled runs: %d, %v", cancelled, err)
			}
		})
	}
}

func TestProviderBrakeWaitsForQuotaReset(t *testing.T) {
	t.Setenv("MULTICA_CONFIG_WRITE_MODE", "off")
	f := newFallbackFixture(t, true)
	ctx, ws := t.Context(), util.MustParseUUID(f.fx.WorkspaceID)
	taskID := f.queue("queued", testutil.Cols{"priority": 4})
	f.exec(`INSERT INTO runtime_rate_limit(runtime_id, workspace_id, snapshot, observed_at)
        VALUES ($1, $2, jsonb_build_object('windows', jsonb_build_array(jsonb_build_object(
            'used_percent', 100, 'resets_at', $3::timestamptz))), $4)`,
		f.runtimes[2], ws, f.now.Add(time.Minute), f.now)
	plan, err := f.svc.PlanProviderBrake(ctx, f.svc.Queries, ws, map[string]string{"claude": "stop"}, projectaccess.Hidden{})
	if err != nil || len(plan.Impacts) != 1 || plan.Impacts[0].AgentID != f.agentID {
		t.Fatalf("known exhausted alternate was considered usable: %+v, %v", plan, err)
	}
	f.limit("claude", "stop", f.now.Add(time.Hour))
	f.sweep(time.Second)
	f.wantAt(0, "both routes held")
	if f.claimOn(0) != "" || f.claimOn(2) != "" {
		t.Fatal("queued task escaped while both providers were held")
	}
	f.sweep(time.Minute)
	f.wantAt(2, "quota reset while the source was still stopped")
	if id := f.claimOn(2); id != taskID {
		t.Fatalf("resumed task %q, want %q", id, taskID)
	}
}

func TestProviderBrakeResumesOnRecoveredSaver(t *testing.T) {
	t.Setenv("MULTICA_CONFIG_WRITE_MODE", "off")
	f := newFallbackFixture(t, true)
	ctx, ws := t.Context(), util.MustParseUUID(f.fx.WorkspaceID)
	urgent := f.queue("queued", testutil.Cols{"priority": 4})
	ordinary := f.queue("queued", testutil.Cols{"priority": 2})
	f.setOnline(2, false)
	modes := map[string]string{"claude": "saver", "codex": "saver"}
	plan, err := f.svc.PlanProviderBrake(ctx, f.svc.Queries, ws, modes, projectaccess.Hidden{})
	if err != nil || len(plan.Impacts) != 1 || plan.Impacts[0].AgentID != f.agentID {
		t.Fatalf("offline alternate should require confirmation: %+v, %v", plan, err)
	}
	for provider := range modes {
		f.limit(provider, "saver", f.now.Add(time.Hour))
	}
	f.exec(`UPDATE workspace SET settings=jsonb_set(settings,ARRAY['provider_limits','claude','hold_agents'],to_jsonb($2::text[])) WHERE id=$1`,
		ws, plan.HoldAgents["claude"])
	f.sweep(time.Second)
	f.wantAt(0, "alternate still offline")
	if got := f.claimOn(0); got != "" {
		t.Fatalf("held source claimed %s", got)
	}
	f.setOnline(2, true)
	f.sweep(time.Second)
	f.wantAt(2, "alternate saver recovered")
	if got := f.claimOn(2); got != urgent {
		t.Fatalf("recovered saver claimed %q, want %q", got, urgent)
	}
	f.sweep(time.Minute)
	f.wantAt(2, "both providers still in saver")
	if got := f.claimOn(2); got != "" {
		t.Fatalf("ordinary work escaped saver: %s", got)
	}
	f.limit("codex", "saver", time.Now().Add(-time.Minute))
	if got := f.claimOn(2); got != ordinary {
		t.Fatalf("after expiry claimed %q, want %q", got, ordinary)
	}
}
