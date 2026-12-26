package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// The comment header labels a comment with the run preset its source task
// actually ran on (RC-559), read from the issue task list.
func TestListTasksByIssueReturnsRunPreset(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	agentID := createHandlerTestAgent(t, "PresetLabelAgent", []byte("[]"))

	var issueID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO issue (workspace_id, title, status, priority, creator_id, creator_type, number, position)
		VALUES ($1, 'preset-label-issue', 'todo', 'medium', $2, 'member', 92559, 0)
		RETURNING id
	`, testWorkspaceID, testUserID).Scan(&issueID); err != nil {
		t.Fatalf("create issue: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(context.Background(), testutil.DeleteIssueByID, issueID) })

	newTask := func() string {
		var id string
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority, issue_id)
			VALUES ($1, (SELECT runtime_id FROM agent WHERE id = $1), 'completed', 0, $2)
			RETURNING id
		`, agentID, issueID).Scan(&id); err != nil {
			t.Fatalf("create task: %v", err)
		}
		t.Cleanup(func() {
			testPool.Exec(context.Background(), `DELETE FROM agent_task_run_preset_attempt WHERE task_id = $1`, id)
			testPool.Exec(context.Background(), testutil.DeleteTaskByID, id)
		})
		return id
	}
	reserved, plain := newTask(), newTask()

	// Two claim generations: the latest one is what produced the comment.
	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent_task_run_preset_attempt (task_id, dispatched_at, workspace_id, runtime_id, tier, model, effort,
			servers, limits, launch_digest, policy_revision, preset_revision, consumes_budget)
		SELECT $1, at, $2, gen_random_uuid(), tier, 'm', effort, '[]', '{}', 'd', 'p', 'r', false
		FROM (VALUES (now() - interval '1 hour', 'eco', 'low'), (now(), 'deep', 'high')) AS v(at, tier, effort)
	`, reserved, testWorkspaceID); err != nil {
		t.Fatalf("create attempts: %v", err)
	}

	for _, view := range []string{"", "?view=timeline"} {
		w := httptest.NewRecorder()
		req := newRequest("GET", "/api/issues/"+issueID+"/task-runs"+view, nil)
		req = withURLParam(req, "id", issueID)
		testHandler.ListTasksByIssue(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		var rows []map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode: %v", err)
		}
		byID := map[string]map[string]any{}
		for _, row := range rows {
			byID[row["id"].(string)] = row
		}
		preset, _ := byID[reserved]["preset"].(map[string]any)
		if preset["tier"] != "deep" || preset["effort"] != "high" {
			t.Errorf("view %q: reserved preset = %v, want deep/high", view, byID[reserved]["preset"])
		}
		if got, ok := byID[plain]["preset"]; ok {
			t.Errorf("view %q: run without a preset carries %v", view, got)
		}
	}
}

func TestRestrictedTaskResponseWithholdsRunPreset(t *testing.T) {
	out, err := json.Marshal(restrictedTaskResponse(AgentTaskResponse{ID: "t", Preset: &TaskPresetData{Tier: "deep", Effort: "high"}}))
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal(out, &row); err != nil {
		t.Fatal(err)
	}
	if got, ok := row["preset"]; ok {
		t.Fatalf("restricted row carries preset %v", got)
	}
}
