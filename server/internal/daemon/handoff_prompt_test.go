package daemon

import (
	"strings"
	"testing"
)

func TestBuildPromptAssignmentHandoffIsPerTurnContext(t *testing.T) {
	note := "Only touch the login flow; do not change payments."
	out := BuildPrompt(Task{IssueID: "issue-123", HandoffNote: note}, "claude")

	for _, want := range []string{note, "handoff note", "multica issue get issue-123"} {
		if !strings.Contains(out, want) {
			t.Fatalf("assignment prompt missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "quick-create assistant") {
		t.Fatalf("handoff task must stay on the assignment prompt branch:\n%s", out)
	}
}

func TestBuildPromptAssignmentWithoutHandoffStaysClean(t *testing.T) {
	out := BuildPrompt(Task{IssueID: "issue-123"}, "claude")
	if strings.Contains(out, "handoff note") {
		t.Fatalf("assignment without a note gained handoff framing:\n%s", out)
	}
}

func TestBuildPromptCommentMemoryRetry(t *testing.T) {
	const note = "The previous run was killed by its memory limit. Check the issue for work already completed or handed off. Continue only what remains. Run memory-heavy steps one at a time with limited parallelism."
	task := Task{
		IssueID:               "issue-123",
		TriggerCommentID:      "comment-123",
		TriggerCommentContent: "Finish the report.",
	}
	for _, mode := range []struct {
		name   string
		header string
		opts   []PromptOption
	}{
		{name: "full", header: "[NEW COMMENT]"},
		{name: "minimal", header: "commented on Multica issue", opts: []PromptOption{WithMinimalBrief()}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			original := BuildPrompt(task, "codex", mode.opts...)
			if !strings.Contains(original, mode.header) || !strings.Contains(original, task.TriggerCommentContent) || strings.Contains(original, "Run handoff note") {
				t.Fatalf("unexpected original comment prompt:\n%s", original)
			}

			retry := task
			retry.HandoffNote = note
			got := BuildPrompt(retry, "codex", mode.opts...)
			for _, want := range []string{mode.header, task.TriggerCommentContent, "> " + note} {
				if !strings.Contains(got, want) {
					t.Errorf("comment retry prompt missing %q:\n%s", want, got)
				}
			}
		})
	}
}
