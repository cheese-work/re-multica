package daemon

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIssueDeadlineIsRunScoped(t *testing.T) {
	var task Task
	err := json.Unmarshal([]byte(`{"issue_id":"issue","prior_session_id":"previous","issue_due_date":"2099-01-12T10:15:00Z","issue_deadline_basis":"workspace p80"}`), &task)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buildPromptBody(task, "codex"), "Deadline:") {
		t.Fatal("deadline entered the stable prompt body")
	}
	got := BuildPrompt(task, "codex")
	for _, want := range []string{"Now (UTC):", "Deadline: 2099-01-12T10:15:00Z", "remaining", "workspace p80", "with a reason"} {
		if !strings.Contains(got, want) {
			t.Errorf("run prompt missing %q", want)
		}
	}
}
