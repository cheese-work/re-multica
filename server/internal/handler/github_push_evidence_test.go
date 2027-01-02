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
	issue := dbfx.Issue(t, "push evidence issue")
	codex := dbfx.Runtime(t, "push evidence Codex", testutil.Cols{"provider": "codex"})
	claude := dbfx.Runtime(t, "push evidence Claude", testutil.Cols{"provider": "claude"})
	agent := dbfx.Agent(t, "push evidence agent", codex)
	reader := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": codex, "status": "running"})
	secondRun := dbfx.Task(t, agent, testutil.Cols{"issue_id": issue, "runtime_id": claude, "status": "running"})
	_, otherIssue := contextReceiptFixture(t, "push evidence other issue")
	dbfx.Cleanup(t, "DELETE FROM github_push_evidence WHERE task_id IN ($1, $2)", reader, secondRun)
	const path = "/api/daemon/tasks/"
	const repo = "tevo-studio/example"
	const ref = "refs/heads/feature"
	base, first, second, human, fourth := strings.Repeat("a", 40), strings.Repeat("b", 40),
		strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
	insert := func(task, before, head, lab string) {
		dbfx.Exec(t, `INSERT INTO github_push_evidence
			(workspace_id, issue_id, task_id, repo, ref, before_sha, head_sha, author_name, author_lab, bot_login)
			SELECT $6, issue_id, id, $2, $3, $4, $5, 'Test (DevPool)', $7, 'test-app'
			FROM agent_task_queue WHERE id = $1`, task, repo, ref, before, head, testWorkspaceID, lab)
	}
	read := func(task, head, branch, lab string, want bool) {
		t.Helper()
		query := url.Values{"repo": {repo}, "ref": {branch}, "head": {head}, "base": {base},
			"author": {"DevPool"}, "lab": {lab}, "bot": {"test-app"}}
		req := withURLParam(newOwnerDaemonRequest(http.MethodGet, path+task+"/github/pushes?"+query.Encode(), nil), "taskId", task)
		var got map[string]bool
		testutil.Call(t, testHandler.ReadGitHubPushEvidence, req).Want(http.StatusOK).JSON(&got)
		if got["recorded"] != want {
			t.Fatalf("recorded(%s, %s, %s) = %v, want %v", task, head, branch, got, want)
		}
	}
	read(reader, first, ref, "openai", false)
	insert(reader, protocol.GitZeroOID, first, "openai")
	read(reader, first, ref, "openai", true)
	insert(secondRun, first, second, "anthropic")
	insert(secondRun, human, fourth, "anthropic")
	read(reader, second, ref, "anthropic", true)
	read(reader, second, ref, "openai", false)
	read(reader, human, ref, "anthropic", false)
	read(reader, fourth, ref, "anthropic", false)
	read(reader, second, ref+"-other", "anthropic", false)
	read(otherIssue, second, ref, "anthropic", false)
}
