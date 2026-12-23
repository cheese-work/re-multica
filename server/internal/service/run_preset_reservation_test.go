package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/agentsecret"
	"github.com/multica-ai/multica/server/internal/runpreset"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const runPresetPolicyJSON = `{
  "revision": "p1", "runtime_id": %q, "sandbox_max": "workspace-write", "auto_compact_limit_max": 200000,
  "servers": {"a": "read"}, "required": ["a"], "base": [{"id": "a", "mode": "read"}],
  "tiers": {
    "eco": {"revision": "eco-v1", "model": "small", "effort": "low", "servers": {}},
    "balanced": {"revision": "balanced-v1", "model": "normal", "effort": "medium", "servers": {}, "timeout_seconds": 600},
    "deep": {"revision": "deep-v1", "model": "large", "effort": "high", "servers": {}}
  }
}`

type runPresetFixture struct {
	db                  db.DBTX
	codec               *agentsecret.Codec
	q                   *db.Queries
	workspace, owner    pgtype.UUID
	member, runtime     pgtype.UUID
	agent               db.Agent
	now                 time.Time
	taskIssue, taskTask []pgtype.UUID
}

// newRunPresetFixture seeds one opted-in agent with an owner (workspace
// owner), a plain member and a runtime. conn is a rolled-back transaction, or
// the pool for tests that need concurrent transactions.
func newRunPresetFixture(t *testing.T, conn db.DBTX) *runPresetFixture {
	t.Helper()
	ctx := t.Context()
	f := &runPresetFixture{db: conn, q: db.New(conn), now: time.Now()}
	f.scan(t, `INSERT INTO workspace (name, slug) VALUES ('presets', 'presets-' || gen_random_uuid()) RETURNING id`, &f.workspace)
	f.scan(t, `INSERT INTO "user" (name, email) VALUES ('owner', 'preset-owner-' || gen_random_uuid() || '@multica.test') RETURNING id`, &f.owner)
	f.scan(t, `INSERT INTO "user" (name, email) VALUES ('member', 'preset-member-' || gen_random_uuid() || '@multica.test') RETURNING id`, &f.member)
	f.exec(t, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner'), ($1, $3, 'member')`, f.workspace, f.owner, f.member)
	f.scan(t, `INSERT INTO agent_runtime (workspace_id, name, runtime_mode, provider, status, owner_id)
		VALUES ($1, 'rt', 'local', 'claude', 'online', $2) RETURNING id`, &f.runtime, f.workspace, f.owner)
	var agentID pgtype.UUID
	f.scan(t, `INSERT INTO agent (workspace_id, name, runtime_mode, runtime_id, owner_id, custom_args)
		VALUES ($1, 'dev', 'local', $2, $3, '["--sandbox","workspace-write","-c","model_auto_compact_token_limit=200000"]') RETURNING id`, &agentID, f.workspace, f.runtime, f.owner)
	var err error
	if f.agent, err = f.q.GetAgent(ctx, agentID); err != nil {
		t.Fatal(err)
	}
	f.settings(t, true, true)
	return f
}

func (f *runPresetFixture) scan(t *testing.T, sql string, dst *pgtype.UUID, args ...any) {
	t.Helper()
	if err := f.db.QueryRow(t.Context(), sql, args...).Scan(dst); err != nil {
		t.Fatal(err)
	}
}

func (f *runPresetFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *runPresetFixture) settings(t *testing.T, enabled, policy bool) {
	t.Helper()
	s := map[string]any{"run_preset_reservations": enabled}
	if policy {
		s["run_presets"] = map[string]json.RawMessage{uuidString(f.agent.ID): json.RawMessage(fmt.Sprintf(runPresetPolicyJSON, uuidString(f.runtime)))}
	}
	raw, _ := json.Marshal(s)
	f.exec(t, `UPDATE workspace SET settings = $2 WHERE id = $1`, f.workspace, raw)
}

// task queues one issue task for the agent on a new issue assigned to it.
func (f *runPresetFixture) task(t *testing.T) pgtype.UUID {
	t.Helper()
	var issue, task pgtype.UUID
	f.scan(t, `INSERT INTO issue (workspace_id, title, creator_type, creator_id, assignee_type, assignee_id, priority, number)
		VALUES ($1, 'work', 'member', $2, 'agent', $3, 'medium', $4) RETURNING id`, &issue, f.workspace, f.owner, f.agent.ID, len(f.taskIssue)+1)
	f.scan(t, `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority)
		VALUES ($1, $2, $3, 'queued', 0) RETURNING id`, &task, f.agent.ID, f.runtime, issue)
	f.taskIssue, f.taskTask = append(f.taskIssue, issue), append(f.taskTask, task)
	return task
}

// launchArgs reads custom_args the way the handler's codec helper does.
func (f *runPresetFixture) launchArgs(a db.Agent) ([]string, error) {
	raw, err := f.codec.Read(agentsecret.FieldAgentCustomArgs, a.WorkspaceID, a.CustomArgs, a.CustomArgsSealed)
	if err != nil {
		return nil, err
	}
	out := []string{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out, nil
}

func (f *runPresetFixture) request(task pgtype.UUID, markers ...string) RunPresetRequest {
	return RunPresetRequest{
		TaskID: task, Selector: f.owner, ExpectedPolicy: "p1", Markers: markers, LaunchArgs: f.launchArgs,
		Supports: func(string, string) string { return "" }, ExpiresAt: f.now.Add(time.Hour),
	}
}

func (f *runPresetFixture) state(t *testing.T, task pgtype.UUID) string {
	t.Helper()
	_, state, err := RunPresetState(t.Context(), f.q, task, f.now, f.launchArgs)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func rolledBack(t *testing.T) *runPresetFixture {
	t.Helper()
	tx, err := sharedTestPool(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return newRunPresetFixture(t, tx)
}

func TestReserveRunPresetBindsOneTaskWithoutTouchingTheAgent(t *testing.T) {
	f := rolledBack(t)
	routine, protected := f.task(t), f.task(t)
	r, err := ReserveRunPreset(t.Context(), f.q, f.request(routine, "triage"), f.now)
	if err != nil {
		t.Fatal(err)
	}
	if r.Tier != "balanced" || r.Reason != "eco_quality_evidence_missing" || r.Work != "routine" ||
		r.PolicyRevision != "p1" || r.PresetRevision != "balanced-v1" || r.Model != "normal" || r.Effort != "medium" ||
		r.RuntimeID != f.runtime || r.SelectedBy != f.owner || r.CanaryCohort.Valid || string(r.Limits) != `{"timeout_seconds": 600}` || string(r.Servers) != `[{"id": "a", "mode": "read"}]` {
		t.Fatalf("routine reservation = %+v", r)
	}
	// A concurrent issue on the same agent binds its own class.
	if p, err := ReserveRunPreset(t.Context(), f.q, f.request(protected, "triage", "security"), f.now); err != nil || p.Tier != "deep" || p.Reason != "protected_deep_only" {
		t.Fatalf("protected reservation = %+v, %v", p, err)
	}
	if _, err := ReserveRunPreset(t.Context(), f.q, f.request(routine, "authoring"), f.now); !errors.Is(err, ErrRunPresetReserved) {
		t.Fatalf("second reservation: %v, want ErrRunPresetReserved", err)
	}
	if again, err := f.q.GetAgentTaskRunPreset(t.Context(), routine); err != nil || again.Tier != "balanced" {
		t.Fatalf("first reservation changed: %+v, %v", again, err)
	}
	after, err := f.q.GetAgent(t.Context(), f.agent.ID)
	if err != nil || after.Model != f.agent.Model || after.ThinkingLevel != f.agent.ThinkingLevel ||
		string(after.CustomArgs) != string(f.agent.CustomArgs) || after.RuntimeID != f.agent.RuntimeID {
		t.Fatalf("agent changed: %+v, %v", after, err)
	}
	if state := f.state(t, routine); state != "active" {
		t.Fatalf("state = %s", state)
	}
	if _, state, err := RunPresetState(t.Context(), f.q, f.task(t), f.now, f.launchArgs); !errors.Is(err, pgx.ErrNoRows) || state != "" {
		t.Fatalf("unreserved task: %q, %v", state, err)
	}
}

func TestReserveRunPresetRefusesLaunchSettingsOutsideTheCeilingBeforeWriting(t *testing.T) {
	f := rolledBack(t)
	for args, reason := range map[string]string{
		`["--sandbox","danger-full-access","-c","model_auto_compact_token_limit=200000"]`:                       "sandbox_above_ceiling",
		`["-c","model_auto_compact_token_limit=200000"]`:                                                        "sandbox_above_ceiling",
		`["--sandbox","workspace-write","-c","sandbox_mode=read-only","-c","model_auto_compact_token_limit=1"]`: "conflicting_control",
		`["--sandbox","workspace-write","-c","model_auto_compact_token_limit=200001"]`:                          "compact_limit_above_cap",
		`["--sandbox","workspace-write"]`:                                                                       "compact_limit_unset",
		`["--profile","wide","-c","model_auto_compact_token_limit=1"]`:                                          "uncomparable_control",
	} {
		f.exec(t, `UPDATE agent SET custom_args = $2 WHERE id = $1`, f.agent.ID, args)
		task := f.task(t)
		if _, err := ReserveRunPreset(t.Context(), f.q, f.request(task, "triage"), f.now); !errors.Is(err, runpreset.ErrLaunch) || !strings.HasSuffix(err.Error(), reason) {
			t.Errorf("%s: %v, want %s", args, err, reason)
		}
		if _, err := f.q.GetAgentTaskRunPreset(t.Context(), task); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: a refused reservation wrote a row: %v", args, err)
		}
	}
	// Arguments sealed without a readable key cannot be checked.
	f.exec(t, `UPDATE agent SET custom_args = '[]', custom_args_sealed = '\x00' WHERE id = $1`, f.agent.ID)
	if _, err := ReserveRunPreset(t.Context(), f.q, f.request(f.task(t), "triage"), f.now); !errors.Is(err, runpreset.ErrLaunch) || !strings.HasSuffix(err.Error(), "launch_args_unreadable") {
		t.Fatalf("unreadable sealed args: %v", err)
	}
	// The same check reads arguments sealed with a configured key.
	codec, err := agentsecret.NewStaticCodec(map[uint32][]byte{1: make([]byte, 32)}, true)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := codec.Seal(agentsecret.FieldAgentCustomArgs, f.workspace, []byte(`["--sandbox","danger-full-access"]`))
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE agent SET custom_args_sealed = $2 WHERE id = $1`, f.agent.ID, sealed)
	f.codec = codec
	r := f.request(f.task(t), "triage")
	if _, err := ReserveRunPreset(t.Context(), f.q, r, f.now); !errors.Is(err, runpreset.ErrLaunch) || !strings.HasSuffix(err.Error(), "sandbox_above_ceiling") {
		t.Fatalf("sealed full-access args: %v", err)
	}
	if sealed, err = codec.Seal(agentsecret.FieldAgentCustomArgs, f.workspace, []byte(`["--sandbox","workspace-write","-c","model_auto_compact_token_limit=200000"]`)); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE agent SET custom_args_sealed = $2 WHERE id = $1`, f.agent.ID, sealed)
	r.TaskID = f.task(t)
	if _, err := ReserveRunPreset(t.Context(), f.q, r, f.now); err != nil {
		t.Fatalf("sealed args at the cap: %v", err)
	}
	// Without a codec helper nothing can be checked.
	r.TaskID, r.LaunchArgs = f.task(t), nil
	if _, err := ReserveRunPreset(t.Context(), f.q, r, f.now); !errors.Is(err, runpreset.ErrLaunch) || !strings.HasSuffix(err.Error(), "launch_args_unreadable") {
		t.Fatalf("no codec helper: %v", err)
	}
	// An authorized workspace-write configuration at the cap reserves once.
	f.exec(t, `UPDATE agent SET custom_args_sealed = NULL, custom_args = '["-c","sandbox_mode=workspace-write","--config=model_auto_compact_token_limit=200000"]' WHERE id = $1`, f.agent.ID)
	task := f.task(t)
	if got, err := ReserveRunPreset(t.Context(), f.q, f.request(task, "triage"), f.now); err != nil || got.Tier != "balanced" {
		t.Fatalf("at the cap: %+v, %v", got, err)
	}
	if _, err := ReserveRunPreset(t.Context(), f.q, f.request(task, "triage"), f.now); !errors.Is(err, ErrRunPresetReserved) {
		t.Fatalf("second reservation at the cap: %v", err)
	}
}

func TestReserveRunPresetRefusesWithoutAuthorityScopeOrOptIn(t *testing.T) {
	f := rolledBack(t)
	task := f.task(t)
	for name, tc := range map[string]struct {
		edit func(*RunPresetRequest)
		want error
	}{
		"plain member":     {func(r *RunPresetRequest) { r.Selector = f.member }, ErrRunPresetSelector},
		"stale preview":    {func(r *RunPresetRequest) { r.ExpectedPolicy = "p0" }, ErrRunPresetStale},
		"unknown work":     {func(r *RunPresetRequest) { r.Markers = []string{"mystery"} }, runpreset.ErrWork},
		"no catalog":       {func(r *RunPresetRequest) { r.Supports = nil }, runpreset.ErrDenied},
		"already expired":  {func(r *RunPresetRequest) { r.ExpiresAt = f.now }, ErrRunPresetTask},
		"missing task":     {func(r *RunPresetRequest) { r.TaskID = f.member }, ErrRunPresetTask},
		"foreign selector": {func(r *RunPresetRequest) { r.Selector = newRunPresetFixture(t, f.db).owner }, ErrRunPresetSelector},
	} {
		r := f.request(task, "triage")
		tc.edit(&r)
		if _, err := ReserveRunPreset(t.Context(), f.q, r, f.now); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	f.settings(t, false, true)
	if _, err := ReserveRunPreset(t.Context(), f.q, f.request(task, "triage"), f.now); !errors.Is(err, ErrRunPresetDisabled) {
		t.Fatalf("reservations off: %v", err)
	}
	f.settings(t, true, false)
	if _, err := ReserveRunPreset(t.Context(), f.q, f.request(task, "triage"), f.now); !errors.Is(err, ErrRunPresetDisabled) {
		t.Fatalf("no policy: %v", err)
	}
	f.settings(t, true, true)
	// Reassigned away, claimed, or a chat task cannot reserve.
	f.exec(t, `UPDATE issue SET assignee_type = 'member', assignee_id = $2 WHERE id = $1`, f.taskIssue[0], f.member)
	if _, err := ReserveRunPreset(t.Context(), f.q, f.request(task, "triage"), f.now); !errors.Is(err, ErrRunPresetTask) {
		t.Fatalf("reassigned: %v", err)
	}
	claimed := f.task(t)
	f.exec(t, `UPDATE agent_task_queue SET status = 'dispatched' WHERE id = $1`, claimed)
	if _, err := ReserveRunPreset(t.Context(), f.q, f.request(claimed, "triage"), f.now); !errors.Is(err, ErrRunPresetTask) {
		t.Fatalf("claimed: %v", err)
	}
	moved := f.task(t)
	var other pgtype.UUID
	f.scan(t, `INSERT INTO agent_runtime (workspace_id, name, runtime_mode, provider, status, owner_id)
		VALUES ($1, 'other', 'local', 'claude', 'online', $2) RETURNING id`, &other, f.workspace, f.owner)
	f.exec(t, `UPDATE agent_task_queue SET runtime_id = $2 WHERE id = $1`, moved, other)
	if _, err := ReserveRunPreset(t.Context(), f.q, f.request(moved, "triage"), f.now); !errors.Is(err, ErrRunPresetTask) {
		t.Fatalf("other runtime: %v", err)
	}
}

func TestRunPresetCanaryIsSingleAndNeedsAnAdmin(t *testing.T) {
	f := rolledBack(t)
	f.exec(t, `UPDATE agent SET owner_id = $2 WHERE id = $1`, f.agent.ID, f.member)
	first, second := f.task(t), f.task(t)
	r := f.request(first, "triage")
	r.Canary, r.Selector = true, f.member // the agent owner alone cannot authorize a canary
	if got, err := ReserveRunPreset(t.Context(), f.q, r, f.now); err != nil || got.Tier != "balanced" || got.CanaryCohort.Valid {
		t.Fatalf("owner canary: %+v, %v", got, err)
	}
	r = f.request(second, "triage")
	r.Canary = true
	got, err := ReserveRunPreset(t.Context(), f.q, r, f.now)
	if err != nil || got.Tier != "eco" || got.Reason != "routine_eco_canary" || !got.CanaryCohort.Valid {
		t.Fatalf("admin canary: %+v, %v", got, err)
	}
	third := f.task(t)
	r = f.request(third, "triage")
	r.Canary = true
	if _, err := ReserveRunPreset(t.Context(), f.q, r, f.now); !errors.Is(err, ErrRunPresetCanaryUsed) {
		t.Fatalf("second canary: %v, want ErrRunPresetCanaryUsed", err)
	}
	// The refused insert leaves the transaction usable.
	if got, err := ReserveRunPreset(t.Context(), f.q, f.request(third, "triage"), f.now); err != nil || got.Tier != "balanced" {
		t.Fatalf("after canary refusal: %+v, %v", got, err)
	}
}

func TestRunPresetStateLapsesOnExpiryCancelReassignmentRerunAndRollback(t *testing.T) {
	f := rolledBack(t)
	reserve := func() pgtype.UUID {
		task := f.task(t)
		if _, err := ReserveRunPreset(t.Context(), f.q, f.request(task, "authoring"), f.now); err != nil {
			t.Fatal(err)
		}
		return task
	}
	task := reserve()
	if _, state, _ := RunPresetState(t.Context(), f.q, task, f.now.Add(time.Hour), f.launchArgs); state != "expired" {
		t.Fatalf("at expiry: %s", state)
	}
	f.exec(t, `UPDATE agent_task_queue SET status = 'cancelled' WHERE id = $1`, task)
	if state := f.state(t, task); state != "cancelled" {
		t.Fatalf("cancelled: %s", state)
	}
	task = reserve()
	issue := f.taskIssue[len(f.taskIssue)-1]
	f.exec(t, `UPDATE issue SET assignee_type = 'member', assignee_id = $2 WHERE id = $1`, issue, f.member)
	if state := f.state(t, task); state != "reassigned" {
		t.Fatalf("reassigned: %s", state)
	}
	// Assigning back while the task is still queued does not revive it.
	f.exec(t, `UPDATE issue SET assignee_type = 'agent', assignee_id = $2 WHERE id = $1`, issue, f.agent.ID)
	if state := f.state(t, task); state != "scope_changed" {
		t.Fatalf("assigned back: %s", state)
	}
	// Nor does closing and reopening the issue.
	closed := reserve()
	closedIssue := f.taskIssue[len(f.taskIssue)-1]
	f.exec(t, `UPDATE issue SET status = 'done' WHERE id = $1`, closedIssue)
	f.exec(t, `UPDATE issue SET status = 'todo' WHERE id = $1`, closedIssue)
	if state := f.state(t, closed); state != "scope_changed" {
		t.Fatalf("closed and reopened: %s", state)
	}
	// An unrelated edit keeps it active.
	kept := reserve()
	f.exec(t, `UPDATE issue SET title = 'renamed' WHERE id = $1`, f.taskIssue[len(f.taskIssue)-1])
	if state := f.state(t, kept); state != "active" {
		t.Fatalf("title edit: %s", state)
	}
	// A rerun is a new task with no reservation.
	f.exec(t, `UPDATE agent_task_queue SET status = 'completed' WHERE id = $1`, task)
	if state := f.state(t, task); state != "task_completed" {
		t.Fatalf("completed: %s", state)
	}
	var rerun pgtype.UUID
	f.scan(t, `INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority) VALUES ($1, $2, $3, 'queued', 0) RETURNING id`, &rerun, f.agent.ID, f.runtime, issue)
	if _, _, err := RunPresetState(t.Context(), f.q, rerun, f.now, f.launchArgs); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("rerun inherited a reservation: %v", err)
	}
	task = reserve()
	f.exec(t, `UPDATE agent SET custom_args = '["--sandbox","danger-full-access"]' WHERE id = $1`, f.agent.ID)
	if state := f.state(t, task); state != "launch_changed" {
		t.Fatalf("sandbox changed: %s", state)
	}
	f.exec(t, `UPDATE agent SET custom_args = $2 WHERE id = $1`, f.agent.ID, f.agent.CustomArgs)
	if state := f.state(t, task); state != "active" {
		t.Fatalf("restored args: %s", state)
	}
	// A narrower limit that still passes the ceiling is a different launch.
	f.exec(t, `UPDATE agent SET custom_args = '["--sandbox","workspace-write","-c","model_auto_compact_token_limit=100000"]' WHERE id = $1`, f.agent.ID)
	if state := f.state(t, task); state != "launch_changed" {
		t.Fatalf("compact limit changed: %s", state)
	}
	f.exec(t, `UPDATE agent SET custom_args = $2 WHERE id = $1`, f.agent.ID, f.agent.CustomArgs)
	f.exec(t, `UPDATE workspace SET settings = jsonb_set(settings, '{run_presets,`+uuidString(f.agent.ID)+`,revision}', '"p2"') WHERE id = $1`, f.workspace)
	if state := f.state(t, task); state != "policy_changed" {
		t.Fatalf("policy changed: %s", state)
	}
	f.settings(t, false, true)
	if state := f.state(t, task); state != "disabled" {
		t.Fatalf("rolled back: %s", state)
	}
}

func TestRunPresetStateLapsesOnStalePresetArchiveOrLostAuthority(t *testing.T) {
	f := rolledBack(t)
	reserve := func(r RunPresetRequest) pgtype.UUID {
		if _, err := ReserveRunPreset(t.Context(), f.q, r, f.now); err != nil {
			t.Fatal(err)
		}
		return r.TaskID
	}
	task := reserve(f.request(f.task(t), "authoring"))
	// Replacing the Balanced revision under the same policy revision.
	f.exec(t, `UPDATE workspace SET settings = jsonb_set(settings, '{run_presets,`+uuidString(f.agent.ID)+`,tiers,balanced,revision}', '"balanced-v2"') WHERE id = $1`, f.workspace)
	if state := f.state(t, task); state != "preset_changed" {
		t.Fatalf("tier revision replaced: %s", state)
	}
	f.settings(t, true, true)
	if state := f.state(t, task); state != "active" {
		t.Fatalf("control after restoring the policy: %s", state)
	}
	f.exec(t, `UPDATE agent SET archived_at = now() WHERE id = $1`, f.agent.ID)
	if state := f.state(t, task); state != "agent_archived" {
		t.Fatalf("archived agent: %s", state)
	}
	f.exec(t, `UPDATE agent SET archived_at = NULL WHERE id = $1`, f.agent.ID)
	// The workspace owner selected a canary; demoting them revokes it, and
	// removing an agent owner's membership revokes their selection.
	r := f.request(f.task(t), "triage")
	r.Canary = true
	canary := reserve(r)
	f.exec(t, `UPDATE agent SET owner_id = $2 WHERE id = $1`, f.agent.ID, f.member)
	r = f.request(f.task(t), "authoring")
	r.Selector = f.member
	byOwner := reserve(r)
	f.exec(t, `UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, f.workspace, f.owner)
	if state := f.state(t, canary); state != "selector_revoked" {
		t.Fatalf("demoted canary selector: %s", state)
	}
	if state := f.state(t, byOwner); state != "active" {
		t.Fatalf("agent owner control: %s", state)
	}
	f.exec(t, `DELETE FROM member WHERE workspace_id = $1 AND user_id = $2`, f.workspace, f.member)
	if state := f.state(t, byOwner); state != "selector_revoked" {
		t.Fatalf("agent owner left the workspace: %s", state)
	}
}

// A demotion racing the reservation either waits for it, and then revokes it
// on read, or commits first and refuses it.
func TestReserveRunPresetSerializesWithSelectorDemotion(t *testing.T) {
	pool := sharedTestPool(t)
	f := newRunPresetFixture(t, pool)
	t.Cleanup(func() { cleanupRunPresetFixture(pool, f) })
	demoted := make(chan error, 1)
	r := f.request(f.task(t), "triage")
	r.Canary = true
	var once sync.Once
	r.Supports = func(string, string) string {
		// Compare checks every tier; demote once, from a second connection.
		once.Do(func() {
			go func() {
				_, err := pool.Exec(context.Background(), `UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, f.workspace, f.owner)
				demoted <- err
			}()
			select {
			case err := <-demoted:
				t.Errorf("demotion committed while the reservation held the selector: %v", err)
				demoted <- err
			case <-time.After(200 * time.Millisecond):
			}
		})
		return ""
	}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, err := ReserveRunPreset(t.Context(), db.New(tx), r, f.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-demoted; err != nil {
		t.Fatal(err)
	}
	f.q = db.New(pool)
	if state := f.state(t, r.TaskID); state != "selector_revoked" {
		t.Fatalf("canary after demotion: %s", state)
	}
	r = f.request(f.task(t), "triage")
	r.Canary = true
	if got, err := ReserveRunPreset(t.Context(), f.q, r, f.now); err == nil && got.CanaryCohort.Valid {
		t.Fatalf("demoted selector reserved a canary: %+v", got)
	}
}

func TestReserveRunPresetConcurrentDuplicatesBindOnce(t *testing.T) {
	pool := sharedTestPool(t)
	f := newRunPresetFixture(t, pool)
	t.Cleanup(func() { cleanupRunPresetFixture(pool, f) })
	task := f.task(t)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
				_, err := ReserveRunPreset(t.Context(), db.New(tx), f.request(task, "triage"), f.now)
				return err
			})
		}()
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, ErrRunPresetReserved):
			t.Errorf("unexpected error: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d concurrent reservations committed, want 1", won)
	}
	if err := db.New(pool).DeleteWorkspaceLeafData(t.Context(), f.workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := db.New(pool).GetAgentTaskRunPreset(t.Context(), task); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("reservation survived workspace teardown: %v", err)
	}
}

func cleanupRunPresetFixture(pool *pgxpool.Pool, f *runPresetFixture) {
	ctx := context.Background()
	_ = db.New(pool).DeleteWorkspaceLeafData(ctx, f.workspace)
	pool.Exec(ctx, `DELETE FROM agent_task_queue WHERE agent_id = $1`, f.agent.ID)
	pool.Exec(ctx, `DELETE FROM issue WHERE workspace_id = $1`, f.workspace)
	pool.Exec(ctx, `DELETE FROM agent WHERE id = $1`, f.agent.ID)
	pool.Exec(ctx, `DELETE FROM agent_runtime WHERE id = $1`, f.runtime)
	pool.Exec(ctx, `DELETE FROM member WHERE workspace_id = $1`, f.workspace)
	pool.Exec(ctx, `DELETE FROM workspace WHERE id = $1`, f.workspace)
	pool.Exec(ctx, `DELETE FROM "user" WHERE id IN ($1, $2)`, f.owner, f.member)
}

// While another transaction writes the issue, a reservation refuses at once
// instead of waiting, so it cannot join a lock cycle with claim.
func TestReserveRunPresetRefusesWithoutWaitingWhileTheIssueIsWritten(t *testing.T) {
	pool := sharedTestPool(t)
	f := newRunPresetFixture(t, pool)
	t.Cleanup(func() { cleanupRunPresetFixture(pool, f) })
	task := f.task(t)
	writer, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(t.Context(), `UPDATE issue SET title = 'editing' WHERE id = $1`, f.taskIssue[0]); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := ReserveRunPreset(ctx, db.New(tx), f.request(task, "triage"), f.now)
		return err
	})
	_ = writer.Rollback(context.Background())
	if !errors.Is(err, ErrRunPresetTask) {
		t.Fatalf("busy issue: %v, want ErrRunPresetTask", err)
	}
	if _, err := ReserveRunPreset(t.Context(), f.q, f.request(task, "triage"), f.now); err != nil {
		t.Fatalf("after the writer finished: %v", err)
	}
}
