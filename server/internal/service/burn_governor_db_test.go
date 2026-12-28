package service

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
)

type fakeQuota struct {
	workspace pgtype.UUID
	rows      []map[string]any
}

func (f fakeQuota) AccountQuota(context.Context) (pgtype.UUID, []map[string]any, bool, error) {
	return f.workspace, f.rows, true, nil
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
	g := BurnGovernor{Queries: f.svc.Queries, Source: fakeQuota{workspace, []map[string]any{quotaRowAt(1, 90, 0.5, time.Now())}}}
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
