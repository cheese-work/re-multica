package service

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type fakeQuota struct {
	workspace pgtype.UUID
	rows      []map[string]any
}

func (f fakeQuota) AccountQuota(context.Context) (pgtype.UUID, []map[string]any, bool, error) {
	return f.workspace, f.rows, true, nil
}

// TestBurnGovernorTickThenAdmission records decisions and checks that the
// workspace setting alone decides whether admission applies them.
func TestBurnGovernorTickThenAdmission(t *testing.T) {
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
	if err != nil || !last.UrgentOnly || last.Enforced {
		t.Fatalf("decision = %+v, err %v; want urgent only, not enforced", last, err)
	}
	enqueue := func() error {
		f.exec(t, `DELETE FROM agent_task_queue WHERE agent_id = $1`, f.agentID)
		_, err := f.svc.EnqueueTaskForIssue(ctx, f.issue(t, f.issueID))
		return err
	}
	wantReason(t, enqueue(), "") // log only

	f.exec(t, `UPDATE workspace SET settings = jsonb_set(settings, '{dispatch}', '{"burn_governor": true}') WHERE id = $1`, f.workspaceID)
	wantReason(t, enqueue(), dispatch.ReasonPaceUrgentOnly)
	wantReason(t, admitWorkspaceRun(ctx, f.svc.Queries, workspace), dispatch.ReasonPaceUrgentOnly)

	f.exec(t, `UPDATE issue SET priority = 'urgent' WHERE id = $1`, f.issueID)
	wantReason(t, enqueue(), "")

	f.exec(t, `UPDATE workspace SET settings = jsonb_set(settings, '{dispatch}', '{"burn_governor": false}') WHERE id = $1`, f.workspaceID)
	f.exec(t, `UPDATE issue SET priority = 'medium' WHERE id = $1`, f.issueID)
	wantReason(t, enqueue(), "") // switched off again
}

// A run the governor refused leaves its issue in todo; closing another issue of
// the agent asks for it again.
func TestBurnGovernorKeepsRefusedTodoPullable(t *testing.T) {
	f := newAdmitFixture(t, `{"burn_governor": true}`)
	next, err := f.svc.Queries.GetNextTodoIssueForAgent(context.Background(), db.GetNextTodoIssueForAgentParams{
		WorkspaceID: util.MustParseUUID(f.workspaceID), AgentID: util.MustParseUUID(f.agentID)})
	if err != nil || util.UUIDToString(next.ID) != f.issueID {
		t.Fatalf("next todo = %s, err %v; want %s", util.UUIDToString(next.ID), err, f.issueID)
	}
}
