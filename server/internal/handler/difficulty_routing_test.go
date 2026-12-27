package handler

import (
	"encoding/json"
	"github.com/multica-ai/multica/server/internal/util"
	"testing"
)

func TestDifficultyRoutingLogOnly(t *testing.T) {
	fx := newStepPresetFixture(t, "Difficulty log", map[string]string{"in_progress": ""}, "gpt-small", "gpt-normal", "gpt-large", "gpt-normal", "gpt-large")
	dbfx.Exec(t, `UPDATE issue SET title='Irreversible data deletion' WHERE id=$1`, fx.IssueID)
	task := claimStep(t, fx, "in_progress")
	if task == nil || task.Agent == nil || task.Agent.Model != "gpt-frontier" {
		t.Fatal("log-only changed dispatch")
	}
	var raw []byte
	if err := testPool.QueryRow(t.Context(), `SELECT context->'difficulty_routing' FROM agent_task_queue WHERE id=$1`, task.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var log map[string]any
	if err := json.Unmarshal(raw, &log); err != nil {
		t.Fatalf("missing routing record: %s %v", raw, err)
	}
	if log["difficulty"] != "hard" || log["rule"] != "irreversible" || log["actual_model"] != "gpt-frontier" || log["proposed_model"] != "gpt-large" || log["applied"] != false {
		t.Fatalf("record: %s", raw)
	}
}

func TestDifficultyRoutingImmutableAndRetryContext(t *testing.T) {
	fx := newStepPresetFixture(t, "Difficulty retry", map[string]string{"in_progress": ""}, "gpt-small", "gpt-normal", "gpt-large", "gpt-normal", "gpt-large")
	task := claimStep(t, fx, "in_progress")
	if task == nil {
		t.Fatal("missing claim")
	}
	id, err := util.ParseUUID(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := testHandler.Queries.GetAgentTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := testHandler.Queries.GetAgent(t.Context(), queued.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := testHandler.Queries.GetAgentRuntime(t.Context(), queued.RuntimeID)
	if err != nil {
		t.Fatal(err)
	}
	issue, err := testHandler.Queries.GetIssue(t.Context(), queued.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an inherited parent decision on a fresh retry's own task ID.
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='dispatched',context=jsonb_set(context,'{difficulty_routing}','{"run":"parent-run","difficulty":"easy"}') WHERE id=$1`, id)
	queued, err = testHandler.Queries.GetAgentTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	issue.Title = "drop the backup volume"
	if err = testHandler.recordDifficultyRouting(t.Context(), &queued, issue, agent, runtime, task); err != nil {
		t.Fatal(err)
	}
	var before, after []byte
	if err = testPool.QueryRow(t.Context(), `SELECT context FROM agent_task_queue WHERE id=$1`, id).Scan(&before); err != nil {
		t.Fatal(err)
	}
	queued.Context = before
	issue.Title = "README typo"
	if err = testHandler.recordDifficultyRouting(t.Context(), &queued, issue, agent, runtime, task); err != nil {
		t.Fatal(err)
	}
	if err = testPool.QueryRow(t.Context(), `SELECT context FROM agent_task_queue WHERE id=$1`, id).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("same run decision changed")
	}
	var out struct {
		Routing struct{ Run, Difficulty string } `json:"difficulty_routing"`
	}
	if err = json.Unmarshal(after, &out); err != nil {
		t.Fatal(err)
	}
	if out.Routing.Run != task.ID || out.Routing.Difficulty != "hard" {
		t.Fatalf("inherited decision not replaced: %s", after)
	}
}

func TestDifficultyRoutingResumedSession(t *testing.T) {
	fx := newStepPresetFixture(t, "Difficulty resume", map[string]string{"in_progress": ""}, "gpt-small", "gpt-normal", "gpt-large", "gpt-normal", "gpt-large")
	task := claimStep(t, fx, "in_progress")
	if task == nil {
		t.Fatal("no run")
	}
	id, _ := util.ParseUUID(task.ID)
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='dispatched',context=context-'difficulty_routing' WHERE id=$1`, id)
	queued, err := testHandler.Queries.GetAgentTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := testHandler.Queries.GetAgent(t.Context(), queued.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := testHandler.Queries.GetAgentRuntime(t.Context(), queued.RuntimeID)
	if err != nil {
		t.Fatal(err)
	}
	issue, err := testHandler.Queries.GetIssue(t.Context(), queued.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	issue.Title = "drop the backup volume"
	task.PriorSessionID = "warm-session"
	if err = testHandler.recordDifficultyRouting(t.Context(), &queued, issue, agent, runtime, task); err != nil {
		t.Fatal(err)
	}
	var model, reason string
	if err = testPool.QueryRow(t.Context(), `SELECT context->'difficulty_routing'->>'proposed_model',context->'difficulty_routing'->>'reason' FROM agent_task_queue WHERE id=$1`, id).Scan(&model, &reason); err != nil {
		t.Fatal(err)
	}
	if model != "gpt-frontier" || reason != "session_affinity" {
		t.Fatalf("%s/%s", model, reason)
	}
}
