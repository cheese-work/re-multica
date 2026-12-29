package handler

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

func TestCompleteTaskWarnsOnUnrecordedReviewPass(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, sha             string
		recorded, throughComment, warn bool
	}{
		{name: "unrecorded", verdict: "PASS", sha: reviewHeadH, warn: true},
		{name: "posted to board", verdict: "PASS", sha: reviewHeadH[:8], throughComment: true, warn: true},
		{name: "stored", verdict: "PASS", sha: reviewHeadH, recorded: true},
		{name: "changes", verdict: "CHANGES NEEDED", sha: reviewHeadH},
		{name: "old head", verdict: "PASS", sha: reviewHeadH2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAgentReviewFixture(t, "codex")
			if tc.recorded {
				f.recordPass(t, reviewHeadH, reviewBaseB)
			}
			output := fmt.Sprintf("**%s** on [PR #7](https://github.com/acme/%s/pull/7) at `%s`.", tc.verdict, f.repo, tc.sha)
			if tc.throughComment {
				dbfx.Exec(t, `INSERT INTO comment (issue_id, workspace_id, author_type, author_id, content, source_task_id)
					VALUES ($1, $2, 'agent', $3, $4, $5)`, f.issueID, testWorkspaceID, f.reviewerID, output, f.taskID)
				output = ""
			}

			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
			t.Cleanup(func() { slog.SetDefault(prev) })
			for range 2 {
				if response := completeTaskViaHandler(t, f.taskID, output); response.Code != http.StatusOK {
					t.Fatalf("completion returned %d: %s", response.Code, response.Body.String())
				}
			}
			got := strings.Count(logs.String(), "agent-review: PASS reported without a stored record")
			if (tc.warn && (got != 1 || !strings.Contains(logs.String(), "head_sha="+reviewHeadH))) || (!tc.warn && got != 0) {
				t.Fatalf("warning count = %d, want warning = %t; logs: %s", got, tc.warn, logs.String())
			}
		})
	}
}
