package handler

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type taskUsageByUserResponse struct {
	Usage []TaskUsageData `json:"usage"`
}

func getTaskUsageByUser(t *testing.T, taskID, userID, workspaceID string) *testutil.Response {
	t.Helper()
	req := withURLParam(asUser(newRequest(http.MethodGet, "/api/tasks/"+taskID+"/usage", nil), userID), "taskId", taskID)
	req = req.WithContext(middleware.SetMemberContext(req.Context(), workspaceID, db.Member{}))
	return testutil.Call(t, testHandler.GetTaskUsageByUser, req)
}

func TestGetTaskUsageByUser_ReturnsRecordedUsage(t *testing.T) {
	_, taskID := contextReceiptFixture(t, "usage")
	dbfx.Exec(t, `
		INSERT INTO task_usage (task_id, provider, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd_ticks)
		VALUES ($1, 'anthropic', 'claude-opus-5', 96000, 34000, 712000, 50000, NULL),
		       ($1, 'openai',    'gpt-5.6-terra', 31000, 12000, 158000, 11000, 3310000000)
	`, taskID)
	dbfx.Cleanup(t, `DELETE FROM task_usage WHERE task_id = $1`, taskID)

	var got taskUsageByUserResponse
	getTaskUsageByUser(t, taskID, testUserID, testWorkspaceID).Want(http.StatusOK).JSON(&got)
	if len(got.Usage) != 2 {
		t.Fatalf("usage = %+v, want two (provider, model) rows", got.Usage)
	}
	opus, terra := got.Usage[0], got.Usage[1]
	if opus.Model != "claude-opus-5" || opus.Provider != "anthropic" || opus.InputTokens != 96000 ||
		opus.OutputTokens != 34000 || opus.CacheReadTokens != 712000 || opus.CacheWriteTokens != 50000 || opus.CostUsdTicks != nil {
		t.Fatalf("opus row = %+v", opus)
	}
	if terra.Model != "gpt-5.6-terra" || terra.CostUsdTicks == nil || *terra.CostUsdTicks != 3310000000 {
		t.Fatalf("terra row = %+v", terra)
	}
}

// A run without usage is not an error: the dialog renders no chip.
func TestGetTaskUsageByUser_EmptyIsList(t *testing.T) {
	_, taskID := contextReceiptFixture(t, "usage empty")
	rec := getTaskUsageByUser(t, taskID, testUserID, testWorkspaceID).Want(http.StatusOK)
	var raw map[string]any
	rec.JSON(&raw)
	if usage, ok := raw["usage"].([]any); !ok || len(usage) != 0 {
		t.Fatalf("usage = %#v, want []", raw["usage"])
	}
}

// Usage is readable exactly where the run's transcript is.
func TestGetTaskUsageByUser_FollowsRunVisibility(t *testing.T) {
	_, taskID := contextReceiptFixture(t, "usage other workspace")
	getTaskUsageByUser(t, taskID, testUserID, "00000000-0000-0000-0000-000000000001").Want(http.StatusNotFound)

	f := newPrivateProjectFixture(t)
	agentID := seededHandlerTestAgent(t)
	secretTask := dbfx.Task(t, agentID, testutil.Cols{"issue_id": f.secretIssue, "runtime_id": testRuntimeID})
	getTaskUsageByUser(t, secretTask, f.outsider, testWorkspaceID).Want(http.StatusNotFound)
	getTaskUsageByUser(t, secretTask, f.insider, testWorkspaceID).Want(http.StatusOK)
}

func TestTaskUsageIncludesToolOutputCounts(t *testing.T) {
	issueID, taskID := contextReceiptFixture(t, "tool output usage")
	_, otherID := contextReceiptFixture(t, "other tool output usage")
	dbfx.Cleanup(t, "DELETE FROM task_usage WHERE task_id = $1", taskID)

	report := func(id, body string) {
		t.Helper()
		req := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/tasks/"+id+"/usage",
			json.RawMessage(body)), "taskId", id)
		testutil.Call(t, testHandler.ReportTaskUsage, req).Want(http.StatusOK)
	}
	read := func(id string) map[string]json.RawMessage {
		t.Helper()
		var got map[string]json.RawMessage
		getTaskUsageByUser(t, id, testUserID, testWorkspaceID).Want(http.StatusOK).JSON(&got)
		return got
	}
	counts := func(id string) map[string]int {
		t.Helper()
		var got map[string]int
		if raw := read(id)["tool_output_counts"]; raw == nil || json.Unmarshal(raw, &got) != nil {
			t.Fatalf("tool_output_counts = %s, want numeric counters", raw)
		}
		return got
	}

	report(taskID, `{"usage":[{"provider":"openai","model":"m","input_tokens":123}]}`)
	const terminal = `{"tool_output_counts":{"results_cut":2,"characters_removed":22100,"characters_read_back":140,"repeated_calls":1,"payload":"must not be stored"}}`
	report(taskID, terminal)
	report(taskID, terminal) // Replaying a report cannot add the same counts twice.
	report(taskID, `{"snapshot":true,"tool_output_counts":{"results_cut":99}}`)
	want := map[string]int{"results_cut": 2, "characters_removed": 22100, "characters_read_back": 140, "repeated_calls": 1}
	if got := counts(taskID); !reflect.DeepEqual(got, want) {
		t.Fatalf("tool_output_counts = %v, want %v", got, want)
	}
	for _, query := range []string{"", "?view=timeline"} {
		path := "/api/issues/" + issueID + "/task-runs" + query
		req := withURLParam(asUser(newRequest(http.MethodGet, path, nil), testUserID), "id", issueID)
		var runs []AgentTaskResponse
		testutil.Call(t, testHandler.ListTasksByIssue, req).Want(http.StatusOK).JSON(&runs)
		if len(runs) != 1 || runs[0].ID != taskID {
			t.Fatalf("runs%s = %+v, want %s", query, runs, taskID)
		}
		var listed map[string]int
		if err := json.Unmarshal(runs[0].ToolOutputCounts, &listed); err != nil || !reflect.DeepEqual(listed, want) {
			t.Fatalf("runs%s tool_output_counts = %v, err = %v, want %v", query, listed, err, want)
		}
	}
	data := read(taskID)
	var usage []TaskUsageData
	if err := json.Unmarshal(data["usage"], &usage); err != nil || len(usage) != 1 || usage[0].InputTokens != 123 {
		t.Fatalf("provider usage = %s, err = %v", data["usage"], err)
	}

	if got := read(otherID)["tool_output_counts"]; got != nil {
		t.Fatalf("unreported tool_output_counts = %s, want absent", got)
	}
	report(otherID, `{"tool_output_counts":{}}`)
	wantZero := map[string]int{"results_cut": 0, "characters_removed": 0, "characters_read_back": 0, "repeated_calls": 0}
	if got := counts(otherID); !reflect.DeepEqual(got, wantZero) {
		t.Fatalf("zero tool_output_counts = %v, want %v", got, wantZero)
	}
}
