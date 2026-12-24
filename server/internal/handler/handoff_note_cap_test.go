package handler

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// A person's handoff note above the cap is refused before anything is written,
// so their words are never cut.
func TestOversizedHandoffNoteFromAPersonIsRefused(t *testing.T) {
	note := strings.Repeat("é", service.MaxHandoffNoteBytes/2+1)
	issueID := createTestIssue(t, "oversized handoff note", "todo", "none")

	updateIssueForTest(t, issueID, map[string]any{"status": "in_progress", "handoff_note": note}).Want(http.StatusBadRequest)
	batch := newRequest("POST", "/api/issues/batch-update", map[string]any{
		"issue_ids": []string{issueID}, "updates": map[string]any{"status": "in_progress", "handoff_note": note},
	})
	testutil.Call(t, testHandler.BatchUpdateIssues, batch).Want(http.StatusBadRequest)

	if status, _, _ := issueStatusAndAssignee(t, issueID); status != "todo" {
		t.Fatalf("issue status = %q, want todo: a refused write changes nothing", status)
	}
	tasks, err := testHandler.Queries.ListTasksByIssue(context.Background(), util.MustParseUUID(issueID))
	if err != nil || len(tasks) != 0 {
		t.Fatalf("tasks = %d, %v; want none", len(tasks), err)
	}
}

// An agent's over-long note is accepted and bounded on the run it starts.
func TestOversizedHandoffNoteFromAnAgentIsBounded(t *testing.T) {
	agentID := createHandlerTestAgent(t, "handoff-cap-agent", nil)
	issueID := createTestIssue(t, "bounded handoff note", "todo", "none")
	req := withURLParam(newRequest("PUT", "/api/issues/"+issueID, map[string]any{
		"assignee_type": "agent", "assignee_id": agentID,
		"handoff_note": "head SHA abc123\n" + strings.Repeat("é", 4000) + "\nnext action: review",
	}), "id", issueID)
	req.Header.Set("X-Actor-Source", "task_token")
	req.Header.Set("X-Agent-ID", agentID)
	testutil.Call(t, testHandler.UpdateIssue, req).Want(http.StatusOK)

	tasks, err := testHandler.Queries.ListTasksByIssue(context.Background(), util.MustParseUUID(issueID))
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %d, %v; want one run", len(tasks), err)
	}
	got := tasks[0].HandoffNote.String
	if len(got) > service.MaxHandoffNoteBytes || !strings.HasPrefix(got, "head SHA abc123\n") || !strings.HasSuffix(got, "\nnext action: review") {
		t.Fatalf("stored note = %d bytes", len(got))
	}
}
