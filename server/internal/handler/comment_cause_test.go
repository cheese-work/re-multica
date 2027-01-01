package handler

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestCreateCommentCauseNotice(t *testing.T) {
	if os.Getenv("MULTICA_CAUSE_POLICY_JSON") == "" {
		policy, err := os.ReadFile("../ciguard/testdata/cause.json")
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("MULTICA_CAUSE_POLICY_JSON", string(policy))
	}
	f := newSupplementFixture(t, "claude", "running", false)
	dbfx.Cleanup(t, testutil.DeleteTasksWhere("issue_id = $1"), f.issueID)
	for _, tc := range []struct {
		text string
		warn bool
	}{
		{"Most likely cause is an expired session.", true},
		{"Most likely cause is an expired session. Run #42", false},
		{"Hypothesis: I suspect a cache causes it. Disprove if it persists without cache.", false},
	} {
		out := postAgentComment(t, f.issueID, f.agentID, f.taskID, map[string]any{"content": tc.text, "parent_id": f.triggerID})
		if out.Content != tc.text || strings.Contains(out.AskGuardNotice, "Read the data") != tc.warn {
			t.Fatalf("unexpected response content %q warning %q", out.Content, out.AskGuardNotice)
		}
	}
	var member CommentResponse
	postCommentForTest(t, f.issueID, "Most likely cause is a stale cache.").Want(http.StatusCreated).JSON(&member)
	if member.AskGuardNotice != "" {
		t.Fatal("member received an agent warning")
	}
	prior := CommentResponse{Content: "Most likely cause is a stale cache.", AskGuardNotice: mutedMentionNotice}
	prior.addCauseNotice("agent")
	if !strings.HasPrefix(prior.AskGuardNotice, mutedMentionNotice+"\nRead the data") {
		t.Fatal("lost existing warning")
	}
}
