package handler

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

func TestReportedReviewVerdict(t *testing.T) {
	const prURL = "https://github.com/acme/app/pull/7"
	for _, tc := range []struct {
		name, message, want string
	}{
		{"full review with findings", "ReviewMan (Claude) reviewed " + reviewHeadH + ": PASS, no blocking findings. [PR verdict](" + prURL + "#issuecomment-123)", "PASS"},
		{"Vietnamese summary", "**PASS** cho [PR](" + prURL + ")", "PASS"},
		{"short head and verdict link", "PASS on `" + reviewHeadH[:8] + "`: [verdict](" + prURL + "#pullrequestreview-123)", "PASS"},
		{"bare full review", "ReviewMan (Claude) reviewed " + reviewHeadH + ": PASS\n[PR verdict](" + prURL + "#issuecomment-123)", "PASS"},
		{"head without link", "Review complete\nPASS on " + reviewHeadH[:7], "PASS"},
		{"changes", "CHANGES NEEDED on [PR](" + prURL + ") at " + reviewHeadH[:8] + ". PASS requires another review.", "CHANGES NEEDED"},
		{"earlier verdict line wins", "CHANGES NEEDED\nPrevious verdict: PASS\n[PR](" + prURL + ")", "CHANGES NEEDED"},
		{"head and base", "**PASS** cho [PR #7](" + prURL + ") tại head `" + reviewHeadH + "`, base `" + reviewBaseB + "`", "PASS"},
		{"head and agent mention", "[@DevPool](mention://agent/4fafa1d9-0000-4000-8000-000000000000) **PASS** on [PR #7](" + prURL + ") at " + reviewHeadH[:8], "PASS"},
		{"stale head with current base", "PASS on [PR #7](" + prURL + ") at " + reviewHeadH2[:8] + ", base " + reviewHeadH, ""},
		{"base alone cannot identify head", "PASS, base " + reviewHeadH, ""},
		{"named summary with head", "ReviewMan: **PASS** on `" + reviewHeadH[:8] + "`", "PASS"},
		{"bold named summary", "**ReviewMan: PASS cho [PR #7](" + prURL + ")**", "PASS"},
		{"named summary with lab", "ReviewMan (Claude): PASS\n[PR](" + prURL + ")", "PASS"},
		{"verdict link in parentheses", "ReviewMan (Claude) reviewed " + reviewHeadH + ": **PASS** ([verdict](" + prURL + "#issuecomment-123))", "PASS"},
		{"verdict link after dot", "ReviewMan · PASS · [verdict](" + prURL + "#issuecomment-123)", "PASS"},
		{"named changes", "ReviewMan: **CHANGES NEEDED** on " + reviewHeadH[:8], "CHANGES NEEDED"},
		{"named prerequisite", "ReviewMan: PASS is required before merging [PR #7](" + prURL + ")", ""},
		{"review prerequisite", "[PR #7](" + prURL + ") needs an independent PASS", ""},
		{"leading PASS prerequisite", "PASS is required before merging [PR #7](" + prURL + ")", ""},
		{"prerequisite before verdict", "An independent PASS is required\nCHANGES NEEDED on [PR #7](" + prURL + ")", "CHANGES NEEDED"},
		{"old head", "PASS on `" + reviewHeadH2[:8] + "`: [verdict](" + prURL + "#issuecomment-123)", ""},
		{"different PR", "PASS cho [PR](" + prURL + "0#issuecomment-123)", ""},
		{"too short", "PASS on " + reviewHeadH[:6], ""},
		{"word boundary", "BYPASS on [PR](" + prURL + ")", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reportedReviewVerdict([]string{tc.message}, prURL, reviewHeadH); got != tc.want {
				t.Errorf("verdict = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCompleteTaskWarnsOnUnrecordedReviewPass(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, sha             string
		recorded, throughComment, warn bool
	}{
		{name: "unrecorded", verdict: "PASS", sha: reviewHeadH, warn: true},
		{name: "posted to board", throughComment: true, warn: true},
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
				output = fmt.Sprintf("**PASS** cho [PR #7](https://github.com/acme/%s/pull/7#issuecomment-123)", f.repo)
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
