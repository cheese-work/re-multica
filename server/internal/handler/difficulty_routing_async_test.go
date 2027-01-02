package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestDifficultyRoutingBatchObserverSurvivesCancellation(t *testing.T) {
	ctx := t.Context()
	runtimeID := createClaimReclaimRuntime(t, ctx, "Routing observer runtime")
	firstAgent, firstIssue := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "First routing observation")
	first := seedQueuedIssueTask(t, ctx, firstAgent, runtimeID, firstIssue)
	secondAgent, secondIssue := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "Second routing observation")
	second := seedQueuedIssueTask(t, ctx, secondAgent, runtimeID, secondIssue)
	dbfx.Exec(t, `UPDATE agent_task_queue SET priority = 100 WHERE id = $1`, first)

	// Only the first fixture's routing write waits. The real batch build
	// deadline still applies, and releasing this lock never gates the response.
	const function = "test_difficulty_routing_wait"
	if err := testutil.ExecDDL(ctx, testPool, fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		PERFORM pg_advisory_xact_lock(hashtextextended(NEW.id::text, 0));
		RETURN NEW;
	END;
	$$;
	CREATE TRIGGER %s BEFORE UPDATE ON agent_task_queue
	FOR EACH ROW WHEN (NEW.id = '%s'::uuid AND NEW.context ? 'difficulty_routing'
		AND NEW.context->'difficulty_routing' IS DISTINCT FROM OLD.context->'difficulty_routing')
	EXECUTE FUNCTION %s()`, function, function, first, function)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := testutil.ExecDDL(context.Background(), testPool,
			`DROP TRIGGER `+function+` ON agent_task_queue; DROP FUNCTION `+function+`()`); err != nil {
			t.Error(err)
		}
	})
	lock, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, first); err != nil {
		t.Fatal(err)
	}

	req := batchClaimRequest(testWorkspaceID, []string{runtimeID}, 2, "")
	requestCtx, cancel := context.WithCancel(req.Context())
	defer cancel()
	w := httptest.NewRecorder()
	testHandler.ClaimTasksByRuntime(w, req.WithContext(requestCtx))
	cancel()
	var response batchClaimResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); w.Code != http.StatusOK || err != nil {
		t.Fatalf("claim response status=%d body=%s", w.Code, w.Body)
	}
	if len(response.Tasks) != 2 || response.Tasks[0].ID != first || response.Tasks[1].ID != second {
		t.Fatalf("expected both tasks while the first observer was blocked, got %+v", response.Tasks)
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForDifficultyRecord(t, first)
	waitForDifficultyRecord(t, second)
}

func TestDifficultyRoutingLateWrite(t *testing.T) {
	for _, tc := range []struct {
		name, status, generation  string
		want, credits, routeFirst bool
	}{
		{"running with early usage", "running", "dispatched_at", true, false, false},
		{"completed with early usage", "completed", "dispatched_at", true, false, false},
		{"credits before routing", "running", "dispatched_at", true, true, false},
		{"credits after routing", "running", "dispatched_at", true, true, true},
		{"requeued", "queued", "dispatched_at", false, false, false},
		{"newer claim", "dispatched", "dispatched_at + interval '1 second'", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			fx := newSquadBriefingClaimFixture(t, ctx, "Late routing record")
			id := dbfx.Task(t, fx.AgentID, testutil.Cols{"runtime_id": fx.RuntimeID, "issue_id": fx.IssueID})
			dbfx.Exec(t, `UPDATE issue SET title='Drop the backup volume' WHERE id=$1`, fx.IssueID)
			dbfx.Exec(t, `UPDATE agent_task_queue SET status='dispatched', dispatched_at=now() WHERE id=$1`, id)
			task, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(id))
			if err != nil {
				t.Fatal(err)
			}
			agent, err := testHandler.Queries.GetAgent(ctx, task.AgentID)
			if err != nil {
				t.Fatal(err)
			}
			runtime, err := testHandler.Queries.GetAgentRuntime(ctx, task.RuntimeID)
			if err != nil {
				t.Fatal(err)
			}
			issue, err := testHandler.Queries.GetIssue(ctx, task.IssueID)
			if err != nil {
				t.Fatal(err)
			}
			dbfx.Exec(t, `UPDATE agent_task_queue SET status=$2, dispatched_at=`+tc.generation+` WHERE id=$1`, id, tc.status)
			const actual = "claude-sonnet-5-6"
			resp := &AgentTaskResponse{Agent: &TaskAgentData{Model: actual}}
			observe := func() {
				t.Helper()
				if err := testHandler.recordDifficultyRouting(ctx, &task, issue, agent, runtime, resp); err != nil {
					t.Fatal(err)
				}
			}
			if tc.routeFirst {
				observe()
			}
			// Reported zero credits are still credit-billing evidence.
			credits := pgtype.Int8{Valid: tc.credits}
			if _, err := testHandler.Queries.UpsertTaskUsage(ctx, db.UpsertTaskUsageParams{
				TaskID: task.ID, Provider: "claude", Model: actual, OutputTokens: 1000, CreditsMicros: credits,
			}); err != nil {
				t.Fatal(err)
			}
			if tc.routeFirst {
				if err := testHandler.recordDifficultyCost(ctx, task, []TaskUsagePayload{{
					Provider: "claude", Model: actual, OutputTokens: 1000, CreditsMicros: &credits.Int64,
				}}); err != nil {
					t.Fatal(err)
				}
			} else {
				observe()
			}
			var proposal, reason *string
			var delta *float64
			dbfx.QueryRow(t, `SELECT context->'difficulty_routing'->>'proposed_model',
				(context->'difficulty_routing'->>'usd_difference')::float8, context->'difficulty_routing'->>'usd_reason'
				FROM agent_task_queue WHERE id=$1`, id).Scan(&proposal, &delta, &reason)
			if tc.want {
				if tc.credits {
					if proposal == nil || *proposal != "claude-opus-5-6" || delta != nil || reason == nil || *reason != "token_evidence_missing" {
						t.Fatalf("credit-billed routing must have no USD delta and reason token_evidence_missing, got proposal=%v delta=%v reason=%v",
							proposal, delta, reason)
					}
					return
				}
				if proposal == nil || *proposal != "claude-opus-5-6" || delta == nil || math.Abs(*delta-0.01) > 1e-9 {
					t.Fatalf("expected an Opus proposal and USD delta of 0.01, got %v / %v", proposal, delta)
				}
			} else if proposal != nil {
				t.Fatalf("stale observation wrote proposal %q", *proposal)
			}
		})
	}
}

func waitForDifficultyRecord(t *testing.T, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var logged bool
		if err := testPool.QueryRow(ctx, `SELECT coalesce(context->'difficulty_routing'->>'run' = id::text,false)
			FROM agent_task_queue WHERE id=$1`, id).Scan(&logged); err != nil {
			t.Fatalf("waiting for routing record for %s: %v", id, err)
		}
		if logged {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("missing routing record for %s: %v", id, ctx.Err())
		case <-ticker.C:
		}
	}
}
