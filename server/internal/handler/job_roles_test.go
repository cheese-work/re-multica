package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func TestClaimJobRoleDirectoryRefreshesOnResume(t *testing.T) {
	ctx := t.Context()
	provider := featureflag.NewStaticProvider()
	priorFlags := testHandler.FeatureFlags
	testHandler.FeatureFlags = featureflag.NewService(provider)
	t.Cleanup(func() { testHandler.FeatureFlags = priorFlags })

	workspaceID := parseUUID(testWorkspaceID)
	firstUser := dbfx.User(t, "Directory First", "directory-first@example.test")
	secondUser := dbfx.User(t, "Directory Second", "directory-second@example.test")
	first := dbfx.Member(t, testWorkspaceID, firstUser, "member")
	second := dbfx.Member(t, testWorkspaceID, secondUser, "member")
	backupUser := dbfx.User(t, "Directory Backup", "directory-backup@example.test")
	backup := dbfx.Member(t, testWorkspaceID, backupUser, "member")

	save := func(holders ...string) {
		t.Helper()
		req := newRequest(http.MethodPut, "/roles/release", map[string]any{"name": "Release QA", "holder_ids": holders, "backup_id": backup})
		req = withURLParam(req, "roleKey", "release")
		req = req.WithContext(middleware.SetMemberContext(req.Context(), testWorkspaceID, db.Member{WorkspaceID: workspaceID}))
		testutil.Call(t, testHandler.PutJobRole, req).Want(http.StatusOK)
	}

	runtimeID := createClaimReclaimRuntime(t, ctx, "Job role directory runtime")
	agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "Job role directory agent")
	claim := func(taskID string) AgentTaskResponse {
		t.Helper()
		req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil)
		req = withURLParam(req, "runtimeId", runtimeID)
		w := testutil.Call(t, testHandler.ClaimTaskByRuntime, req).Want(http.StatusOK)
		var result struct{ Task *AgentTaskResponse }
		w.JSON(&result)
		if result.Task == nil || result.Task.ID != taskID {
			t.Fatalf("claim did not deliver %s: %s", taskID, w.Body.String())
		}
		return *result.Task
	}
	complete := func(id, session string) {
		t.Helper()
		dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', session_id = $2,
			started_at = now() - interval '1 second', completed_at = now() WHERE id = $1`, id, session)
	}

	save(first, second)
	provider.Set(featureflags.JobRoleDirectory, featureflag.Rule{Default: true})
	firstTask := createDispatchedClaimFixtureTask(t, ctx, agentID, runtimeID, issueID, "120 seconds", false)
	initial := claim(firstTask)
	const expected = `- "Release QA" (release)
  - "Directory First"
  - "Directory Second"
  - "Directory Backup" (backup)`
	if !strings.Contains(initial.WorkspaceContext, expected) ||
		strings.Contains(initial.WorkspaceContext, "directory-first@example.test") ||
		strings.Contains(initial.WorkspaceContext, first) || strings.Contains(initial.WorkspaceContext, backup) {
		t.Fatalf("unexpected initial role context: %q", initial.WorkspaceContext)
	}
	const session = "job-role-directory-prior-session"
	complete(firstTask, session)
	save(second)

	resumeTask, _ := createCommentTriggeredClaimTask(t, ctx, agentID, runtimeID, issueID, nil)
	resumed := claim(resumeTask)
	if resumed.PriorSessionID != session || !strings.Contains(resumed.WorkspaceContext, "\n  - \"Directory Second\"\n  - \"Directory Backup\" (backup)") ||
		strings.Contains(resumed.WorkspaceContext, "Directory First") {
		t.Fatalf("resume = %q with role context %q", resumed.PriorSessionID, resumed.WorkspaceContext)
	}
	complete(resumeTask, "job-role-directory-resumed-session")
	provider.Set(featureflags.JobRoleDirectory, featureflag.Rule{})
	offTask, _ := createCommentTriggeredClaimTask(t, ctx, agentID, runtimeID, issueID, nil)
	if off := claim(offTask); strings.Contains(off.WorkspaceContext, "Job role directory:") {
		t.Fatalf("flag off still supplied role context: %q", off.WorkspaceContext)
	}
}
