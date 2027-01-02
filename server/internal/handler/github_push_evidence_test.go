package handler

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestGitHubPushEvidenceRequiresContinuousIssueHistory(t *testing.T) {
	_, reader := contextReceiptFixture(t, "push evidence reader")
	_, otherIssue := contextReceiptFixture(t, "push evidence other issue")
	dbfx.Cleanup(t, "DELETE FROM github_push_evidence WHERE task_id = $1", reader)
	const path = "/api/daemon/tasks/"
	const repo = "tevo-studio/example"
	const ref = "refs/heads/feature"
	base, first, second, human, fourth := strings.Repeat("a", 40), strings.Repeat("b", 40),
		strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
	insert := func(task, before, head string) {
		dbfx.Exec(t, `INSERT INTO github_push_evidence
			(workspace_id, issue_id, task_id, repo, ref, before_sha, head_sha, author_name, author_lab, bot_login)
			SELECT $6, issue_id, id, $2, $3, $4, $5, 'Test (DevPool)', 'openai', 'test-app'
			FROM agent_task_queue WHERE id = $1`, task, repo, ref, before, head, testWorkspaceID)
	}
	read := func(task, head, branch string, want bool) {
		t.Helper()
		query := url.Values{"repo": {repo}, "ref": {branch}, "head": {head}, "base": {base},
			"author": {"DevPool"}, "lab": {"openai"}, "bot": {"test-app"}}
		req := withURLParam(newOwnerDaemonRequest(http.MethodGet, path+task+"/github/pushes?"+query.Encode(), nil), "taskId", task)
		var got map[string]bool
		testutil.Call(t, testHandler.ReadGitHubPushEvidence, req).Want(http.StatusOK).JSON(&got)
		if got["recorded"] != want {
			t.Fatalf("recorded(%s, %s, %s) = %v, want %v", task, head, branch, got, want)
		}
	}
	read(reader, first, ref, false)
	insert(reader, protocol.GitZeroOID, first)
	insert(reader, first, second)
	insert(reader, human, fourth)
	read(reader, second, ref, true)
	read(reader, human, ref, false)
	read(reader, fourth, ref, false)
	read(reader, second, ref+"-other", false)
	read(otherIssue, second, ref, false)
}
