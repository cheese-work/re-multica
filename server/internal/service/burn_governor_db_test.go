package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type fakeQuota struct {
	workspace pgtype.UUID
	rows      []map[string]any
	err       error
}

func (f fakeQuota) AccountQuota(context.Context) (pgtype.UUID, []map[string]any, bool, error) {
	return f.workspace, f.rows, true, f.err
}

// TestBurnGovernorOnlyRecords: a tick records its decision, and admission
// answers the same with the workspace setting on and off.
func TestBurnGovernorOnlyRecords(t *testing.T) {
	f := newAdmitFixture(t, `{}`)
	ctx := context.Background()
	workspace := util.MustParseUUID(f.workspaceID)
	t.Cleanup(func() {
		f.pool.Exec(context.Background(), `DELETE FROM burn_decision WHERE workspace_id = $1`, f.workspaceID)
	})
	g := BurnGovernor{Queries: f.svc.Queries, Source: fakeQuota{workspace: workspace, rows: []map[string]any{quotaRowAt(1, 90, 0.5, time.Now())}}}
	at := time.Now().Truncate(15 * time.Minute)
	for range 2 { // the same tick twice records one decision
		if err := g.Tick(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	last, err := f.svc.Queries.GetLatestBurnDecision(ctx, workspace)
	if err != nil || !last.UrgentOnly {
		t.Fatalf("decision = %+v, err %v; want urgent only", last, err)
	}
	for _, settings := range []string{`{"dispatch": {"burn_governor": false}}`, `{"dispatch": {"burn_governor": true}}`} {
		f.exec(t, `UPDATE workspace SET settings = $2::jsonb WHERE id = $1`, f.workspaceID, settings)
		f.exec(t, `DELETE FROM agent_task_queue WHERE agent_id = $1`, f.agentID)
		_, err := f.svc.EnqueueTaskForIssue(ctx, f.issue(t, f.issueID))
		wantReason(t, err, "")
		wantReason(t, admitWorkspaceRun(ctx, f.svc.Queries, workspace), "")
	}
}

func TestBurnGovernorDecisionReplaysFromLog(t *testing.T) {
	f := newAdmitFixture(t, "{}")
	ctx := t.Context()
	workspace := util.MustParseUUID(f.workspaceID)
	t.Cleanup(func() {
		f.pool.Exec(context.Background(), `DELETE FROM burn_decision WHERE workspace_id = $1`, f.workspaceID)
	})
	f.exec(t, `UPDATE agent SET max_concurrent_tasks = 4 WHERE id = $1`, f.agentID)
	now := time.Now().UTC()
	source := &fakeQuota{workspace: workspace, rows: []map[string]any{quotaRowAt(2, 90, 0.5, now)}}
	g := BurnGovernor{Queries: f.svc.Queries, Source: source, Tasks: f.svc}
	if err := g.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	check := func(steps int32, urgent, failed bool, reason string) {
		t.Helper()
		row, err := f.svc.Queries.GetLatestBurnDecision(ctx, workspace)
		if err != nil || row.Steps != steps || row.UrgentOnly != urgent {
			t.Fatalf("decision steps=%d urgent=%v err=%v", row.Steps, row.UrgentOnly, err)
		}
		var state BurnState
		if err := json.Unmarshal(row.Detail, &state); err != nil {
			t.Fatal(err)
		}
		e := state.Evaluation
		if e == nil || e.ReadFailed != failed || e.Rejected["2/5h"].Reason != reason {
			t.Fatal("missing rejection evidence")
		}
		var pace *float64
		if row.Pace.Valid {
			pace = &row.Pace.Float64
		}
		if gotSteps, gotUrgent := e.level(pace); int32(gotSteps) != steps || gotUrgent != urgent {
			t.Fatal("stored inputs did not reproduce the decision")
		}
		if strings.Contains(string(row.Detail), "private fixture text") {
			t.Fatal("private source text reached the log")
		}
	}
	source.err = errors.New("private fixture text")
	source.rows = []map[string]any{quotaRowAt(2, 10, 0.5, now)}
	if err := g.Tick(ctx, now.Add(time.Minute)); !errors.Is(err, source.err) {
		t.Fatal("upstream failure was not returned")
	}
	check(1, true, true, "missing_window")
	source.err = nil
	source.rows = []map[string]any{
		{"account_id": int64(2), "window": "5h", "rejection_reason": "no_active_window", "account_name": "private fixture text"},
	}
	if err := g.Tick(ctx, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	check(0, false, false, "no_active_window")
}

func TestBurnGovernorSaverDoesNotChangeAdmission(t *testing.T) {
	f := newFallbackFixture(t, true)
	workspace := util.MustParseUUID(f.fx.WorkspaceID)
	t.Cleanup(func() {
		f.pool.Exec(context.Background(), `DELETE FROM burn_decision WHERE workspace_id = $1`, workspace)
	})
	// Enable real provider admission, with a human limit on the other provider.
	f.limit("codex", "stop", f.now.Add(time.Hour))
	settings := func() []byte {
		t.Helper()
		var value []byte
		if err := f.pool.QueryRow(t.Context(), `SELECT settings FROM workspace WHERE id = $1`, workspace).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	before := settings()
	source := &fakeQuota{workspace: workspace}
	g := BurnGovernor{Queries: f.svc.Queries, Source: source, Tasks: f.svc}
	tick := func(i int, used float64, want string, admitted bool) {
		t.Helper()
		at := f.now.Add(time.Duration(i-6) * time.Minute)
		row := quotaRowAt(1, used, 0.5, f.now)
		row["observed_at"] = burnTimeString(at)
		row["account_name"] = "private fixture text"
		source.rows = []map[string]any{row}
		if err := g.Tick(t.Context(), at); err != nil {
			t.Fatal(err)
		}
		last, err := f.svc.Queries.GetLatestBurnDecision(t.Context(), workspace)
		if err != nil {
			t.Fatal(err)
		}
		var got struct{ Decision string }
		got = decodeProvider(t, last.Detail, "claude", got)
		if got.Decision != want || bytes.Contains(last.Detail, []byte("private fixture text")) {
			t.Fatalf("want %q and no account name, got %s", want, last.Detail)
		}
		if !bytes.Equal(before, settings()) {
			t.Fatal("quota tick changed workspace settings")
		}
		id := f.queue("queued", testutil.Cols{"priority": 1})
		claimed := f.claimOn(0)
		if (admitted && claimed != id) || (!admitted && claimed != "") {
			t.Fatalf("%s: low-priority admission returned %q, want admitted=%t", want, claimed, admitted)
		}
		f.exec(`DELETE FROM agent_task_queue WHERE id = $1`, id)
	}

	tick(0, 90, "normal", true)
	tick(1, 90, "would_start_saver", true)
	// A real human limit must still be enforced when the meter would release it.
	f.limit("claude", "saver", f.now.Add(time.Hour))
	before = settings()
	tick(2, 25, "saver", false)
	tick(3, 25, "would_end_saver", false)
}

func TestBurnGovernorAppliesProviderSaver(t *testing.T) {
	f := newFallbackFixture(t, true)
	workspace := util.MustParseUUID(f.fx.WorkspaceID)
	f.exec(`UPDATE workspace SET settings = settings || '{"provider_saver_auto":true}' WHERE id = $1`, workspace)
	t.Cleanup(func() {
		f.pool.Exec(context.Background(), `DELETE FROM burn_decision WHERE workspace_id = $1`, workspace)
	})
	f.exec(`DELETE FROM agent_runtime_pool_member WHERE agent_id = $1`, f.agentID)
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	source := &fakeQuota{workspace: workspace}
	g := BurnGovernor{Queries: f.svc.Queries, Source: source, Tasks: f.svc}
	tick := func(i int, used float64) {
		t.Helper()
		at := f.now.Add(time.Duration(i-6) * time.Minute)
		row := quotaRowAt(1, used, 0.5, f.now)
		row["window"], row["observed_at"], row["resets_at"] = "7d", burnTimeString(at), burnTimeString(f.now.Add(72*time.Hour))
		source.rows = []map[string]any{row}
		if err := g.Tick(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	tick(0, 90)
	tick(1, 90)
	if !strings.Contains(logs.String(), `"agents_without_route":1`) {
		t.Fatalf("missing unrouted agent count: %s", &logs)
	}
	var mode, owner string
	var until time.Time
	err := f.pool.QueryRow(t.Context(), `SELECT policy->>'mode', policy->>'source', (policy->>'until')::timestamptz
		FROM (SELECT settings #> '{meter_provider_limits,claude}' AS policy FROM workspace WHERE id = $1) w`, workspace).Scan(&mode, &owner, &until)
	if err != nil || mode != "saver" || owner != "quota_meter" || !until.After(f.now) || until.After(time.Now().Add(24*time.Hour)) {
		t.Fatalf("meter policy = %s %s %s, err = %v", mode, owner, until, err)
	}
	low := f.queue("queued", testutil.Cols{"priority": 1})
	var reason string
	if err := f.pool.QueryRow(t.Context(), `SELECT provider_wait_reason(t, r) FROM agent_task_queue t
		JOIN agent_runtime r ON r.id = t.runtime_id WHERE t.id = $1`, low).Scan(&reason); err != nil || reason != "Quota meter: saver" {
		t.Fatalf("low-priority wait reason = %q, err = %v", reason, err)
	}
	review := f.queue("queued", testutil.Cols{"workflow_step": "agent_review"})
	if got := f.claimOn(0); got != review {
		t.Fatalf("agent without a route claimed %s, want review %s", got, review)
	}
	urgent := f.queue("queued", testutil.Cols{"priority": 4})
	if got := f.claimOn(0); got != urgent {
		t.Fatalf("agent without a route claimed %s, want urgent %s", got, urgent)
	}
	if got := f.claimOn(0); got != "" {
		t.Fatalf("low work claimed during saver: %s", got)
	}
	tick(2, 25)
	tick(3, 25)
	if got := f.claimOn(0); got != low {
		t.Fatalf("low work after recovery = %s, want %s", got, low)
	}
}

func TestBurnGovernorBothProvidersSaverAndMissingReset(t *testing.T) {
	f := newFallbackFixture(t, true)
	ws := util.MustParseUUID(f.fx.WorkspaceID)
	f.exec(`UPDATE workspace SET settings = settings || '{"provider_saver_auto":true}' WHERE id = $1`, ws)
	source := &fakeQuota{workspace: ws}
	g := BurnGovernor{Queries: f.svc.Queries, Source: source, Tasks: f.svc}
	t.Cleanup(func() {
		f.pool.Exec(context.Background(), `DELETE FROM burn_decision WHERE workspace_id = $1`, ws)
	})

	// Start saver on both providers in the same tick.
	for _, age := range []time.Duration{4 * time.Minute, 3 * time.Minute} {
		at := f.now.Add(-age)
		claude, codex := quotaRowAt(1, 91, 0.5, f.now), quotaRowAt(2, 91, 0.5, f.now)
		codex["platform"] = "openai"
		claude["observed_at"], codex["observed_at"] = burnTimeString(at), burnTimeString(at)
		source.rows = []map[string]any{claude, codex}
		if err := g.Tick(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		f.sweep(time.Second)
		f.wantAt(0, "both providers in saver")
	}
	low := f.queue("queued", testutil.Cols{"priority": 1})
	urgent := f.queue("queued", testutil.Cols{"priority": 4})
	if f.claimOn(0) != urgent || f.claimOn(0) != "" {
		t.Fatal("both providers in saver should admit urgent and hold low")
	}
	// Switch off while the saved policies are still present.
	f.exec(`UPDATE workspace SET settings = settings || '{"provider_saver_auto":false}' WHERE id = $1`, ws)
	if f.claimOn(0) != low {
		t.Fatal("turning off the switch did not restore admission")
	}
	f.exec(`UPDATE workspace SET settings = settings || '{"provider_saver_auto":true}' WHERE id = $1`, ws)
	past := f.now.Add(-time.Minute)
	f.exec(`UPDATE burn_decision SET detail = jsonb_set(
		jsonb_set(detail, '{providers,claude,saver_reset_at}', to_jsonb($2::timestamptz)),
		'{providers,codex,saver_reset_at}', to_jsonb($2::timestamptz)) WHERE workspace_id = $1`, ws, past)
	source.rows = nil
	source.err = errors.New("quota unavailable")
	if err := g.Tick(t.Context(), f.now); !errors.Is(err, source.err) {
		t.Fatalf("missing reading error = %v", err)
	}
	var active bool
	if err := f.pool.QueryRow(t.Context(), `SELECT settings ? 'meter_provider_limits' FROM workspace WHERE id = $1`, ws).Scan(&active); err != nil || active {
		t.Fatalf("meter limits after recorded resets = %t, err = %v", active, err)
	}
}

func TestBurnGovernorConcurrentHumanPolicyWins(t *testing.T) {
	f := newFallbackFixture(t, true)
	ctx := t.Context()
	ws := util.MustParseUUID(f.fx.WorkspaceID)
	enabled := `{"provider_saver_auto":true}`
	f.exec(`UPDATE workspace SET settings = $2::jsonb WHERE id = $1`, ws, enabled)
	t.Cleanup(func() {
		f.pool.Exec(context.Background(), `DELETE FROM burn_decision WHERE workspace_id = $1`, ws)
	})
	first, second := f.now.Add(-4*time.Minute), f.now.Add(-3*time.Minute)
	row := quotaRowAt(1, 90, 0.5, f.now)
	row["observed_at"] = burnTimeString(first)
	g := BurnGovernor{Queries: f.svc.Queries, Source: fakeQuota{workspace: ws, rows: []map[string]any{row}}, Tasks: f.svc}
	if err := g.Tick(ctx, first); err != nil {
		t.Fatal(err)
	}

	writer, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	human := `{"provider_saver_auto":true,"provider_limits":{"enabled":true,
		"claude":{"mode":"normal","reason":"human decision","until":"2099-01-01T00:00:00Z"},
		"codex":{"mode":"stop","reason":"human decision","until":"2099-01-01T00:00:00Z"}}}`
	if _, err := db.New(writer).ApplyApprovedWorkspaceSettings(ctx, db.ApplyApprovedWorkspaceSettingsParams{ID: ws, Settings: []byte(human)}); err != nil {
		t.Fatal(err)
	}
	row["observed_at"] = burnTimeString(second)
	tickCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- g.Tick(tickCtx, second) }()
	probe := time.NewTicker(20 * time.Millisecond)
	defer probe.Stop()
	for blocked := false; !blocked; {
		if err := f.pool.QueryRow(tickCtx, `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE locktype = 'advisory' AND NOT granted
			  AND $1::int = ANY(pg_blocking_pids(pid)))`, writer.Conn().PgConn().PID()).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("tick completed while the human policy lock was held: %v", err)
		case <-probe.C:
		case <-tickCtx.Done():
			t.Fatal(tickCtx.Err())
		}
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var matches bool
	if err := f.pool.QueryRow(ctx, `SELECT settings = $2::jsonb FROM workspace WHERE id = $1`, ws, human).Scan(&matches); err != nil || !matches {
		t.Fatalf("human settings changed, err = %v", err)
	}
}
