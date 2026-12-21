package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const runPresetClaimPolicy = `{
  "revision": "p1", "runtime_id": %q, "sandbox_max": "danger-full-access",
  "servers": {}, "required": [], "base": [],
  "tiers": {
    "eco": {"revision": "eco-v1", "model": "small", "effort": "low", "servers": {}},
    "balanced": {"revision": "balanced-v1", "model": "normal", "effort": "medium", "servers": {}, "timeout_seconds": 600},
    "deep": {"revision": "deep-v1", "model": "large", "effort": "high", "servers": {}}
  }
}`

// reservedRunPresetTask opts the test workspace in for one new agent and
// returns its runtime and a queued task holding a reservation for the given
// work markers, made through the reviewed RC-153 path. No markers leaves the
// task unreserved.
func reservedRunPresetTask(t *testing.T, markers ...string) (runtimeID, taskID string) {
	t.Helper()
	runtimeID, taskID, _ = reserveRunPresetAs(t, testUserID, markers...)
	return runtimeID, taskID
}

// reserveRunPresetAs reserves as selector and also returns the agent.
func reserveRunPresetAs(t *testing.T, selector string, markers ...string) (runtimeID, taskID, agentID string) {
	t.Helper()
	ctx := t.Context()
	runtimeID = dbfx.Runtime(t, "Preset claim rt")
	agentID = dbfx.Agent(t, fmt.Sprintf("Preset claim agent %d", time.Now().UnixNano()), runtimeID)
	issueID := dbfx.Issue(t, "Preset claim issue", testutil.Cols{"assignee_type": "agent", "assignee_id": agentID})
	taskID = seedQueuedIssueTask(t, ctx, agentID, runtimeID, issueID)

	var before []byte
	dbfx.QueryRow(t, `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&before)
	t.Cleanup(func() {
		testPool.Exec(ctx, `UPDATE workspace SET settings = $2 WHERE id = $1`, testWorkspaceID, before)
		testPool.Exec(ctx, `DELETE FROM agent_task_run_preset_attempt WHERE task_id = $1`, taskID)
		testPool.Exec(ctx, `DELETE FROM agent_task_run_preset WHERE task_id = $1`, taskID)
	})
	patch := fmt.Sprintf(`{"run_preset_reservations": true, "run_presets": {%q: %s}}`, agentID, fmt.Sprintf(runPresetClaimPolicy, runtimeID))
	dbfx.Exec(t, `UPDATE workspace SET settings = COALESCE(settings, '{}'::jsonb) || $2::jsonb WHERE id = $1`, testWorkspaceID, patch)
	if len(markers) == 0 {
		return runtimeID, taskID, agentID
	}
	if _, err := service.ReserveRunPreset(ctx, db.New(testPool), service.RunPresetRequest{
		TaskID: parseUUID(taskID), Selector: parseUUID(selector), ExpectedPolicy: "p1", Markers: markers,
		LaunchArgs: testHandler.agentCustomArgs, Supports: func(string, string) string { return "" },
		ExpiresAt: time.Now().Add(time.Hour),
	}, time.Now()); err != nil {
		t.Fatalf("reserve: %v", err)
	}
	return runtimeID, taskID, agentID
}

func claimRunPresetTask(t *testing.T, batch bool, runtimeID, capabilities string) *AgentTaskResponse {
	t.Helper()
	w := httptest.NewRecorder()
	if batch {
		testHandler.ClaimTasksByRuntime(w, batchClaimRequest(testWorkspaceID, []string{runtimeID}, 1, capabilities))
	} else {
		req := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil), "runtimeId", runtimeID)
		if capabilities != "" {
			req.Header.Set("X-Client-Capabilities", capabilities)
		}
		testHandler.ClaimTaskByRuntime(w, req)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("claim: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Task  *AgentTaskResponse  `json:"task"`
		Tasks []AgentTaskResponse `json:"tasks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	if batch && len(resp.Tasks) > 0 {
		return &resp.Tasks[0]
	}
	return resp.Task
}

func runPresetClaimOutcome(t *testing.T, taskID string) (status, reason string, attempts int) {
	t.Helper()
	dbfx.QueryRow(t, `SELECT status, COALESCE(failure_reason, ''),
		(SELECT count(*) FROM agent_task_run_preset_attempt WHERE task_id = q.id)
		FROM agent_task_queue q WHERE id = $1`, taskID).Scan(&status, &reason, &attempts)
	return status, reason, attempts
}

func forEachClaimPath(t *testing.T, run func(t *testing.T, batch bool)) {
	for _, batch := range []bool{false, true} {
		t.Run(map[bool]string{false: "runtime", true: "batch"}[batch], func(t *testing.T) { run(t, batch) })
	}
}

// A capable daemon gets the reserved tier as a receipt that matches the
// attempt the claim stored.
func TestClaimFreezesTheReservedRunPreset(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	forEachClaimPath(t, func(t *testing.T, batch bool) {
		runtimeID, taskID := reservedRunPresetTask(t, "security")
		task := claimRunPresetTask(t, batch, runtimeID, protocol.DaemonCapabilityRunPresetV1)
		if task == nil || task.ID != taskID || task.RunPreset == nil {
			t.Fatalf("claim = %+v", task)
		}
		got := *task.RunPreset
		if got.Tier != "deep" || got.Model != "large" || got.Effort != "high" || got.PolicyRevision != "p1" || got.PresetRevision != "deep-v1" {
			t.Fatalf("receipt = %+v", got)
		}
		var stored db.AgentTaskRunPresetAttempt
		dbfx.QueryRow(t, `SELECT tier, launch_digest, dispatched_at FROM agent_task_run_preset_attempt WHERE task_id = $1`, taskID).
			Scan(&stored.Tier, &stored.LaunchDigest, &stored.DispatchedAt)
		if stored.Tier != got.Tier || stored.LaunchDigest != got.LaunchDigest || !stored.DispatchedAt.Time.Equal(got.Attempt) {
			t.Fatalf("stored attempt %+v != receipt %+v", stored, got)
		}
	})
}

// A daemon that does not advertise run-preset-v1 never receives the task.
func TestClaimRefusesARunPresetTheDaemonCannotApply(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	forEachClaimPath(t, func(t *testing.T, batch bool) {
		runtimeID, taskID := reservedRunPresetTask(t, "authoring")
		if task := claimRunPresetTask(t, batch, runtimeID, ""); task != nil {
			t.Fatalf("unsupported daemon received %+v", task)
		}
		if status, reason, n := runPresetClaimOutcome(t, taskID); status != "failed" || reason != "agent_error.runtime_version_unsupported" || n != 0 {
			t.Fatalf("outcome = %s %s %d", status, reason, n)
		}
	})
}

// A reservation that lapsed before claim fails the task before launch on
// both paths instead of running it on the agent's own settings. Switching
// presets off or removing the agent's policy lapses it too, and the
// reservation stays as written.
func TestClaimRefusesALapsedRunPreset(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	settings := func(path, value string) string {
		return `UPDATE workspace SET settings = jsonb_set(settings, '{` + path + `}', '` + value + `') WHERE id = $1`
	}
	lapses := map[string]func(t *testing.T, taskID, agentID, admin string){
		"scope changed": func(t *testing.T, taskID, _, _ string) {
			dbfx.Exec(t, `UPDATE issue SET status = 'in_review' WHERE id = (SELECT issue_id FROM agent_task_queue WHERE id = $1)`, taskID)
		},
		"opt-in off": func(t *testing.T, _, agentID, _ string) {
			dbfx.Exec(t, settings("run_preset_reservations", "false"), testWorkspaceID)
		},
		"policy removed": func(t *testing.T, _, agentID, _ string) {
			dbfx.Exec(t, `UPDATE workspace SET settings = settings #- '{run_presets,`+agentID+`}' WHERE id = $1`, testWorkspaceID)
		},
		"preset replaced": func(t *testing.T, _, agentID, _ string) {
			dbfx.Exec(t, settings("run_presets,"+agentID+",tiers,balanced,revision", `"balanced-v2"`), testWorkspaceID)
		},
		"rights lost": func(t *testing.T, _, _, admin string) {
			dbfx.Exec(t, `UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, testWorkspaceID, admin)
		},
	}
	for name, lapse := range lapses {
		t.Run(name, func(t *testing.T) {
			forEachClaimPath(t, func(t *testing.T, batch bool) {
				admin := dbfx.User(t, "Preset selector", fmt.Sprintf("preset-selector-%d@example.test", time.Now().UnixNano()))
				dbfx.Exec(t, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'admin')`, testWorkspaceID, admin)
				t.Cleanup(func() {
					testPool.Exec(t.Context(), `DELETE FROM member WHERE workspace_id = $1 AND user_id = $2`, testWorkspaceID, admin)
				})
				runtimeID, taskID, agentID := reserveRunPresetAs(t, admin, "authoring")
				lapse(t, taskID, agentID, admin)
				if task := claimRunPresetTask(t, batch, runtimeID, protocol.DaemonCapabilityRunPresetV1); task != nil {
					t.Fatalf("lapsed preset delivered %+v", task)
				}
				if status, reason, n := runPresetClaimOutcome(t, taskID); status != "failed" || reason != "invalid_task_identity" || n != 0 {
					t.Fatalf("outcome = %s %s %d", status, reason, n)
				}
				var kept int
				dbfx.QueryRow(t, `SELECT count(*) FROM agent_task_run_preset WHERE task_id = $1 AND tier = 'balanced'`, taskID).Scan(&kept)
				if kept != 1 {
					t.Fatal("reservation was not kept")
				}
			})
		})
	}
}

// A redelivered task gets a second receipt of the same tier, and only the
// first attempt reserves the budget.
func TestClaimRunPresetRedeliveryReservesTheBudgetOnce(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	forEachClaimPath(t, func(t *testing.T, batch bool) {
		runtimeID, taskID := reservedRunPresetTask(t, "authoring")
		first := claimRunPresetTask(t, batch, runtimeID, protocol.DaemonCapabilityRunPresetV1)
		dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'queued' WHERE id = $1`, taskID)
		second := claimRunPresetTask(t, batch, runtimeID, protocol.DaemonCapabilityRunPresetV1)
		if first == nil || second == nil || first.RunPreset == nil || second.RunPreset == nil {
			t.Fatalf("claims = %+v, %+v", first, second)
		}
		a, b := *first.RunPreset, *second.RunPreset
		if !a.ConsumesBudget || b.ConsumesBudget || a.Tier != b.Tier || a.LaunchDigest != b.LaunchDigest || !b.Attempt.After(a.Attempt) {
			t.Fatalf("receipts = %+v, %+v", a, b)
		}
		var n, budgets int
		dbfx.QueryRow(t, `SELECT count(*), count(*) FILTER (WHERE consumes_budget) FROM agent_task_run_preset_attempt WHERE task_id = $1`, taskID).Scan(&n, &budgets)
		if n != 2 || budgets != 1 {
			t.Fatalf("attempts = %d, budgets = %d", n, budgets)
		}
	})
}

// Unreserved tasks claim exactly as before, with or without the capability.
func TestClaimWithoutRunPresetIsUnchanged(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	forEachClaimPath(t, func(t *testing.T, batch bool) {
		for _, capabilities := range []string{"", protocol.DaemonCapabilityRunPresetV1} {
			runtimeID, taskID := reservedRunPresetTask(t)
			task := claimRunPresetTask(t, batch, runtimeID, capabilities)
			if task == nil || task.ID != taskID || task.RunPreset != nil {
				t.Fatalf("legacy claim = %+v", task)
			}
			if status, _, n := runPresetClaimOutcome(t, taskID); status != "dispatched" || n != 0 {
				t.Fatalf("legacy outcome = %s %d", status, n)
			}
		}
	})
}

// raceStarter wraps the task service's transactions. In the first one that
// touches run preset tables it commits flip from another connection just
// before the statement numbered at (0-based) from that point.
type raceStarter struct {
	service.TxStarter
	at, n int
	armed bool
	flip  func()
}

type raceTx struct {
	pgx.Tx
	r *raceStarter
}

func (s *raceStarter) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.TxStarter.Begin(ctx)
	return &raceTx{Tx: tx, r: s}, err
}

func (x *raceTx) step(sql string) {
	r := x.r
	if !r.armed && strings.Contains(sql, "agent_task_run_preset") {
		r.armed = true
	}
	if !r.armed {
		return
	}
	if r.n == r.at && r.flip != nil {
		r.flip()
		r.flip = nil
	}
	r.n++
}

func (x *raceTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	x.step(sql)
	return x.Tx.Exec(ctx, sql, args...)
}

func (x *raceTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	x.step(sql)
	return x.Tx.Query(ctx, sql, args...)
}

func (x *raceTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	x.step(sql)
	return x.Tx.QueryRow(ctx, sql, args...)
}

// On both claim paths, one concurrent commit moves the reservation from
// "selector demoted" to "presets switched off and selector restored". It is
// placed at every statement boundary of the claim's run preset check. Both
// states refuse delivery, so no placement may deliver the task or write an
// attempt. The control without a commit still delivers.
func TestClaimRunPresetNeverMixesPolicyAndSelectorAcrossACommit(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	forEachClaimPath(t, func(t *testing.T, batch bool) {
		for at := -1; ; at++ { // -1 is the control: no concurrent commit
			admin := dbfx.User(t, "Preset selector", fmt.Sprintf("preset-race-%d@example.test", time.Now().UnixNano()))
			dbfx.Exec(t, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'admin')`, testWorkspaceID, admin)
			t.Cleanup(func() {
				testPool.Exec(context.Background(), `DELETE FROM member WHERE workspace_id = $1 AND user_id = $2`, testWorkspaceID, admin)
			})
			runtimeID, taskID, _ := reserveRunPresetAs(t, admin, "authoring")
			starter := &raceStarter{TxStarter: testHandler.TaskService.TxStarter, at: at}
			done := make(chan error, 1)
			if at >= 0 {
				dbfx.Exec(t, `UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, testWorkspaceID, admin)
				starter.flip = func() {
					go func() {
						done <- pgx.BeginFunc(context.Background(), testPool, func(tx pgx.Tx) error {
							if _, err := tx.Exec(context.Background(), `UPDATE member SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2`, testWorkspaceID, admin); err != nil {
								return err
							}
							_, err := tx.Exec(context.Background(), `UPDATE workspace SET settings = jsonb_set(settings, '{run_preset_reservations}', 'false') WHERE id = $1`, testWorkspaceID)
							return err
						})
					}()
					select {
					case err := <-done:
						done <- err
					case <-time.After(500 * time.Millisecond): // waits on the claim's locks
					}
				}
			}
			original := testHandler.TaskService.TxStarter
			testHandler.TaskService.TxStarter = starter
			task := claimRunPresetTask(t, batch, runtimeID, protocol.DaemonCapabilityRunPresetV1)
			testHandler.TaskService.TxStarter = original
			fired := starter.flip == nil && at >= 0
			if fired {
				if err := <-done; err != nil {
					t.Fatalf("concurrent commit: %v", err)
				}
			}
			_, _, attempts := runPresetClaimOutcome(t, taskID)
			if at < 0 {
				if task == nil || task.RunPreset == nil || attempts != 1 {
					t.Fatalf("control: claim %+v, attempts %d", task, attempts)
				}
				continue
			}
			if task != nil || attempts != 0 {
				t.Fatalf("commit before statement %d: delivered %+v, attempts %d", at, task != nil, attempts)
			}
			if !fired {
				break // every boundary was covered
			}
		}
	})
}

// Rollback with pending work and an existing receipt: after presets are
// switched off, a pending reserved task is refused at claim and the receipt of
// a delivered one is kept and still starts. A reserved task claimed without
// the check, as a reverted server would, cannot start.
func TestClaimRunPresetRollbackFencesPendingWorkAndKeepsReceipts(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	forEachClaimPath(t, func(t *testing.T, batch bool) {
		ctx := t.Context()
		deliveredRuntime, delivered := reservedRunPresetTask(t, "authoring")
		task := claimRunPresetTask(t, batch, deliveredRuntime, protocol.DaemonCapabilityRunPresetV1)
		if task == nil || task.RunPreset == nil {
			t.Fatalf("delivered claim = %+v", task)
		}
		pendingRuntime, pending := reservedRunPresetTask(t, "authoring")
		_, reverted := reservedRunPresetTask(t, "authoring")
		dbfx.Exec(t, `UPDATE workspace SET settings = jsonb_set(settings, '{run_preset_reservations}', 'false') WHERE id = $1`, testWorkspaceID)

		if got := claimRunPresetTask(t, batch, pendingRuntime, protocol.DaemonCapabilityRunPresetV1); got != nil {
			t.Fatalf("pending reserved task delivered after switch-off: %+v", got)
		}
		if status, reason, n := runPresetClaimOutcome(t, pending); status != "failed" || reason != "invalid_task_identity" || n != 0 {
			t.Fatalf("pending outcome = %s %s %d", status, reason, n)
		}
		var receipts int
		dbfx.QueryRow(t, `SELECT count(*) FROM agent_task_run_preset_attempt WHERE task_id = $1 AND consumes_budget`, delivered).Scan(&receipts)
		if receipts != 1 {
			t.Fatalf("delivered receipt kept = %d", receipts)
		}
		if _, err := testHandler.TaskService.StartTask(ctx, parseUUID(delivered)); err != nil {
			t.Fatalf("delivered task with its receipt cannot start: %v", err)
		}

		dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'dispatched', dispatched_at = now() WHERE id = $1`, reverted)
		if _, err := testHandler.TaskService.StartTask(ctx, parseUUID(reverted)); err == nil {
			t.Fatal("reserved task claimed without the check started")
		}
		var started bool
		dbfx.QueryRow(t, `SELECT started_at IS NOT NULL FROM agent_task_queue WHERE id = $1`, reverted).Scan(&started)
		if started {
			t.Fatal("reserved task claimed without the check is marked started")
		}
	})
}

// A stop committed after an Eco canary was reserved refuses it on both claim
// paths before launch, keeps the Eco reservation and never rebinds it.
func TestClaimRefusesPendingEcoOfAStoppedCohort(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	for _, stopped := range []bool{false, true} {
		t.Run(map[bool]string{false: "unstopped", true: "stopped"}[stopped], func(t *testing.T) {
			forEachClaimPath(t, func(t *testing.T, batch bool) {
				runtimeID, taskID, agentID := reserveRunPresetAs(t, testUserID)
				if _, err := service.ReserveRunPreset(t.Context(), db.New(testPool), service.RunPresetRequest{
					TaskID: parseUUID(taskID), Selector: parseUUID(testUserID), ExpectedPolicy: "p1", Markers: []string{"triage"}, Canary: true,
					LaunchArgs: testHandler.agentCustomArgs, Supports: func(string, string) string { return "" }, ExpiresAt: time.Now().Add(time.Hour),
				}, time.Now()); err != nil {
					t.Fatalf("reserve canary: %v", err)
				}
				cohort := strings.Join([]string{testWorkspaceID, agentID, runtimeID, "routine", "p1", "eco-v1"}, "|")
				t.Cleanup(func() {
					testPool.Exec(context.Background(), `DELETE FROM run_preset_eco_stop WHERE cohort = $1`, cohort)
				})
				if stopped {
					dbfx.Exec(t, `INSERT INTO run_preset_eco_stop (cohort, workspace_id, reason)
					VALUES ($1, $2, 'first_pass_below_floor')`, cohort, testWorkspaceID)
				}
				task := claimRunPresetTask(t, batch, runtimeID, protocol.DaemonCapabilityRunPresetV1)
				status, reason, n := runPresetClaimOutcome(t, taskID)
				switch {
				case !stopped && (task == nil || task.RunPreset == nil || task.RunPreset.Tier != "eco" || n != 1):
					t.Fatalf("unstopped canary: %+v, %d attempts", task, n)
				case stopped && (task != nil || status != "failed" || reason != "invalid_task_identity" || n != 0):
					t.Fatalf("stopped canary delivered: %+v, %s %s %d", task, status, reason, n)
				}
				var kept int
				dbfx.QueryRow(t, `SELECT count(*) FROM agent_task_run_preset WHERE task_id = $1 AND tier = 'eco'`, taskID).Scan(&kept)
				if kept != 1 {
					t.Fatal("eco reservation was not kept")
				}
			})
		})
	}
}
