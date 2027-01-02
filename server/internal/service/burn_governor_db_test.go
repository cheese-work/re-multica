package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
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
	g := BurnGovernor{Queries: f.svc.Queries, Source: source}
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
	g := BurnGovernor{Queries: f.svc.Queries, Source: source}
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
