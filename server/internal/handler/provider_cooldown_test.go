package handler

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Transient provider rejections (429 / 500 / 502 / 503 / 504 / 529) requeue the task after a
// persisted cooldown. Everything here runs through the server's own fail,
// promote and claim paths, so no model is involved at any step.

type cooldownFixture struct {
	runtimeID, agentID, issueID string
}

func newCooldownFixture(t *testing.T, name string) cooldownFixture {
	t.Helper()
	if testHandler == nil || testPool == nil {
		t.Fatal("database required: these are acceptance tests")
	}
	f := cooldownFixture{runtimeID: dbfx.Runtime(t, "cooldown-rt-"+name)}
	f.agentID = dbfx.Agent(t, "cooldown-agent-"+name, f.runtimeID)
	f.issueID = dbfx.Issue(t, "provider cooldown "+name, testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   f.agentID,
	})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
	})
	return f
}

func (f cooldownFixture) running(t *testing.T, maxAttempts int) string {
	t.Helper()
	return dbfx.Task(t, f.agentID, testutil.Cols{
		"issue_id":     f.issueID,
		"runtime_id":   f.runtimeID,
		"status":       "running",
		"attempt":      1,
		"max_attempts": maxAttempts,
	})
}

func (f cooldownFixture) fail(t *testing.T, taskID, errMsg string) {
	t.Helper()
	if _, err := testHandler.TaskService.FailTask(context.Background(), parseUUID(taskID),
		errMsg, "", "", "", "", false, "", ""); err != nil {
		t.Fatalf("FailTask(%q): %v", errMsg, err)
	}
}

type cooldownChild struct {
	id, status           string
	attempt, maxAttempts int32
	fireAt               *time.Time
}

func cooldownChildren(t *testing.T, parentID string) []cooldownChild {
	t.Helper()
	rows, err := testPool.Query(context.Background(), `
		SELECT id::text, status, attempt, max_attempts, fire_at
		FROM agent_task_queue WHERE parent_task_id = $1`, parentID)
	if err != nil {
		t.Fatalf("list children: %v", err)
	}
	defer rows.Close()
	var out []cooldownChild
	for rows.Next() {
		var c cooldownChild
		if err := rows.Scan(&c.id, &c.status, &c.attempt, &c.maxAttempts, &c.fireAt); err != nil {
			t.Fatalf("scan child: %v", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list children: %v", err)
	}
	return out
}

// failExpectingCooldown fails the task and asserts exactly one deferred child
// whose eligibility time is delay after the failure.
func (f cooldownFixture) failExpectingCooldown(t *testing.T, taskID, errMsg string, delay time.Duration) cooldownChild {
	t.Helper()
	before := time.Now()
	f.fail(t, taskID, errMsg)
	after := time.Now()
	children := cooldownChildren(t, taskID)
	if len(children) != 1 {
		t.Fatalf("%q: retry children = %d, want 1", errMsg, len(children))
	}
	c := children[0]
	if c.status != "deferred" || c.fireAt == nil {
		t.Fatalf("%q: child status = %q fire_at = %v, want deferred with fire_at", errMsg, c.status, c.fireAt)
	}
	// Postgres keeps microseconds, so widen the bracket by one.
	lo, hi := before.Add(delay-time.Microsecond), after.Add(delay+time.Microsecond)
	if c.fireAt.Before(lo) || c.fireAt.After(hi) {
		t.Fatalf("%q: fire_at = %v, want within [%v, %v]", errMsg, c.fireAt, lo, hi)
	}
	return c
}

func (f cooldownFixture) comments(t *testing.T) string {
	t.Helper()
	var all string
	if err := testPool.QueryRow(context.Background(),
		`SELECT COALESCE(string_agg(content, E'\n'), '') FROM comment WHERE issue_id = $1`, f.issueID).Scan(&all); err != nil {
		t.Fatalf("read comments: %v", err)
	}
	return all
}

func setCooldownStatus(t *testing.T, taskID, status string) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(),
		`UPDATE agent_task_queue SET status = $2 WHERE id = $1`, taskID, status); err != nil {
		t.Fatalf("set status: %v", err)
	}
}

func expireCooldown(t *testing.T, taskID string) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(),
		`UPDATE agent_task_queue SET fire_at = now() - interval '1 millisecond' WHERE id = $1`, taskID); err != nil {
		t.Fatalf("expire cooldown: %v", err)
	}
}

// restartedTaskService holds no state from the service that armed the cooldown.
func restartedTaskService() *service.TaskService {
	return service.NewTaskService(db.New(testPool), testPool, testHandler.TaskService.Hub, testHandler.TaskService.Bus)
}

func TestProviderCooldown_ScheduleAndExhaustion(t *testing.T) {
	for name, errMsg := range map[string]string{
		"429":      `API Error: 429 {"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`,
		"503":      `unexpected status 503 Service Unavailable: upstream is down`,
		"503-code": `API error (attempt 3): request failed: unexpected status code 503`,
		"500":      `API Error: 500 Internal server error`,
		"502":      `API Error: 502 Upstream authentication failed`,
		"502-line": `unexpected status 502 Bad Gateway: Upstream service temporarily unavailable`,
		"504":      `API Error: 504 Gateway Timeout`,
		"529":      `API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newCooldownFixture(t, "schedule-"+name)
			taskID := f.running(t, 2)
			for i, delay := range []time.Duration{30 * time.Second, 2 * time.Minute, 5 * time.Minute} {
				child := f.failExpectingCooldown(t, taskID, errMsg, delay)
				if child.attempt != int32(i+2) || child.maxAttempts != 4 {
					t.Fatalf("child attempt = %d/%d, want %d/4", child.attempt, child.maxAttempts, i+2)
				}
				if got := f.comments(t); got != "" {
					t.Fatalf("a pending retry must stay silent, got comment %q", got)
				}
				taskID = child.id
				setCooldownStatus(t, taskID, "running")
			}
			f.fail(t, taskID, errMsg)
			if n := len(cooldownChildren(t, taskID)); n != 0 {
				t.Fatalf("fourth failure created %d retries, want 0", n)
			}
			if got := f.comments(t); strings.Count(got, "Automatic retries exhausted after 4 attempts") != 1 {
				t.Fatalf("exhaustion not reported exactly once, comments = %q", got)
			}
		})
	}
}

func TestProviderCooldown_RequeueSurvivesRestartAndClaimsOnce(t *testing.T) {
	ctx := context.Background()
	f := newCooldownFixture(t, "replay")
	parentID := f.running(t, 2)
	child := f.failExpectingCooldown(t, parentID, "API Error: 502 Upstream authentication failed", 30*time.Second)
	restarted := restartedTaskService()

	early, err := restarted.ClaimTaskForRuntime(ctx, parseUUID(f.runtimeID))
	if err != nil || early != nil {
		t.Fatalf("claim during cooldown = %v, %v; want nothing", early, err)
	}

	expireCooldown(t, child.id)
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		claimed []string
		start   = make(chan struct{})
	)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			task, err := restarted.ClaimTaskForRuntime(ctx, parseUUID(f.runtimeID))
			if err != nil {
				t.Errorf("concurrent claim: %v", err)
				return
			}
			if task != nil {
				mu.Lock()
				claimed = append(claimed, uuidToString(task.ID))
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	if len(claimed) != 1 || claimed[0] != child.id {
		t.Fatalf("claims after cooldown = %v, want exactly %s", claimed, child.id)
	}

	setCooldownStatus(t, child.id, "running")
	if _, err := restarted.CompleteTask(ctx, parseUUID(child.id), []byte(`{}`), "", "", "", false, "", ""); err != nil {
		t.Fatalf("complete retry: %v", err)
	}
	if n := len(cooldownChildren(t, child.id)); n != 0 {
		t.Fatalf("success left %d further retries", n)
	}
}

func TestProviderCooldown_CancelledRetryNeverRuns(t *testing.T) {
	ctx := context.Background()
	f := newCooldownFixture(t, "cancel")
	child := f.failExpectingCooldown(t, f.running(t, 2), "API Error: 429 Too Many Requests", 30*time.Second)
	if _, err := testHandler.TaskService.CancelTask(ctx, parseUUID(child.id)); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	expireCooldown(t, child.id)
	task, err := testHandler.TaskService.ClaimTaskForRuntime(ctx, parseUUID(f.runtimeID))
	if err != nil || task != nil {
		t.Fatalf("claim after cancel = %v, %v; want nothing", task, err)
	}
}

func TestProviderCooldown_TerminalFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		errMsg      string
		maxAttempts int
	}{
		"auth-401":       {"API Error: 401 invalid api key", 2},
		"auth-401-text":  {"API Error: 401 Upstream authentication failed", 2},
		"auth-403":       {"API Error: 403 Forbidden", 2},
		"tool-http-502":  {"deploy check failed: HTTP 502 Bad Gateway", 2},
		"quota-429":      {"API Error: 429 You've hit your limit", 2},
		"tool-http-503":  {"deploy check failed: HTTP 503 Service Unavailable", 2},
		"number-only":    {"exit status 1 after 429 events", 2},
		"retry-disabled": {"API Error: 529 Overloaded", 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCooldownFixture(t, name)
			taskID := f.running(t, tc.maxAttempts)
			f.fail(t, taskID, tc.errMsg)
			if n := len(cooldownChildren(t, taskID)); n != 0 {
				t.Fatalf("%q created %d retries, want 0", tc.errMsg, n)
			}
		})
	}
}

// A pending retry must not wake whoever delegated the work, on the daemon's
// fail path or the sweeper's. The exhausted case shows the wake is wired.
func TestProviderCooldown_DelegatorWakesOnlyOnExhaustion(t *testing.T) {
	const errMsg = "API Error: 502 Upstream authentication failed"
	ctx := context.Background()
	for _, path := range []string{"fail", "sweeper"} {
		for name, attempt := range map[string]int{"pending": 1, "exhausted": 4} {
			t.Run(path+"/"+name, func(t *testing.T) {
				source := newCooldownFixture(t, "source-"+path+name)
				worker := newCooldownFixture(t, "worker-"+path+name)
				sourceTaskID := dbfx.Task(t, source.agentID, testutil.Cols{
					"issue_id": source.issueID, "runtime_id": source.runtimeID, "status": "completed",
					"originator_user_id": testUserID, "accountable_user_id": testUserID,
					"originator_source": "direct_human",
				})
				taskID := dbfx.Task(t, worker.agentID, testutil.Cols{
					"issue_id": worker.issueID, "runtime_id": worker.runtimeID, "status": "running",
					"attempt": attempt, "max_attempts": 4,
					"originator_user_id": testUserID, "accountable_user_id": testUserID,
					"originator_source": "delegation", "delegated_from_task_id": sourceTaskID,
					"trigger_evidence_kind": "comment",
				})

				if path == "fail" {
					worker.fail(t, taskID, errMsg)
				} else {
					if _, err := testPool.Exec(ctx, `
						UPDATE agent_task_queue SET status = 'failed', completed_at = now(),
							failure_reason = 'agent_error.provider_server_error', error = $2
						WHERE id = $1`, taskID, errMsg); err != nil {
						t.Fatalf("mark failed: %v", err)
					}
					task, err := db.New(testPool).GetAgentTask(ctx, parseUUID(taskID))
					if err != nil {
						t.Fatalf("load task: %v", err)
					}
					testHandler.TaskService.HandleFailedTasks(ctx, []db.AgentTaskQueue{task})
				}

				var woken int
				if err := testPool.QueryRow(ctx, `
					SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND id <> $2`,
					source.issueID, sourceTaskID).Scan(&woken); err != nil {
					t.Fatalf("count delegator runs: %v", err)
				}
				if name == "pending" {
					if n := len(cooldownChildren(t, taskID)); n != 1 {
						t.Fatalf("retry children = %d, want 1", n)
					}
					if woken != 0 || source.comments(t) != "" || worker.comments(t) != "" {
						t.Fatalf("pending retry: delegator runs = %d, comments = %q / %q; want silence",
							woken, source.comments(t), worker.comments(t))
					}
				} else if woken != 1 || source.comments(t) == "" {
					t.Fatalf("exhausted: delegator runs = %d, comments = %q; want one wake", woken, source.comments(t))
				}
			})
		}
	}
}
