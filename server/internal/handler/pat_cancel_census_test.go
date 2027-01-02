package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestPATCancellationWriterCensus(t *testing.T) {
	// All current run-state writers update the guarded table. A new writer
	// must be checked for caller propagation and request-wide rollback.
	want := []string{
		"CancelAgentTask", "CancelAgentTaskByUser", "CancelAgentTaskWithReason",
		"CancelAgentTasksByAgent", "CancelAgentTasksByChatSession", "CancelAgentTasksByDoc",
		"CancelAgentTasksByDocExceptOriginator", "CancelAgentTasksByDocThread", "CancelAgentTasksByIssue",
		"CancelAgentTasksByRuntimeOrAgent", "CancelAgentTasksByTriggerComment", "CancelAgentTasksStartedByMember",
		"CancelNonOwnerTasksByRuntime", "CancelPendingAgentTask", "CancelPendingProjectCheckinTasksForSession",
		"CancelPendingTasksByIssueAndAgentInThread", "CancelProjectMainChatTasksForLeadClear",
		"CancelQueuedAgentTask", "CancelQueuedAgentTasksForSession", "CancelQueuedIssueTaskForReassign",
		"CancelSupersededDeferredRetriesForRuntimes", "CancelUnclaimedAssignmentTasks", "CancelUnstartedIssueWakeupTasks",
		"CancelUnstartedWakeupTasks", "SupersedeStaleMergedWakeups",
	}
	update := regexp.MustCompile(`(?is)\bupdate\s+(?:public\.)?agent_task_queue\s+(?:(?:as\s+)?\w+\s+)?set\s+(.*?)(?:\bwhere\b|\breturning\b|;|$)`)
	cancel := regexp.MustCompile(`(?is)\bstatus\s*=\s*(?:'cancelled'|case\b[^;]*?'cancelled'|[@$]\w+|sqlc\.(?:n?arg)\s*\()`)
	writesCancelled := func(sql string) bool {
		for _, match := range update.FindAllStringSubmatch(sql, -1) {
			if cancel.MatchString(match[1]) {
				return true
			}
		}
		return false
	}
	var got []string
	queries := filepath.Join("..", "..", "pkg", "db", "queries")
	queryFiles, err := filepath.Glob(filepath.Join(queries, "*.sql"))
	if err != nil || len(queryFiles) == 0 {
		t.Fatalf("find cancellation queries: %v", err)
	}
	for _, path := range queryFiles {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, query := range strings.Split(string(body), "-- name: ") {
			if writesCancelled(query) {
				got = append(got, strings.Fields(query)[0])
			}
		}
	}
	// Changes to an existing writer's callers need the same review as a new
	// writer: a request must carry its principal to the owning transaction.
	callerWriters := append(slices.Clone(want), "TeardownRuntime", "DeleteChatSessionRows",
		"CancelTasksForAgent", "CancelTasksForIssueTx", "CancelIssueRunsByUser", "CancelUnclaimedAssignmentTasksTx")
	wantCallers := strings.Fields(`
		handler/account_deletion_cleanup.go:deleteAccountChatSession
		handler/agent.go:CancelAgentTasks
		handler/chat.go:DeleteChatSession
		handler/chat.go:SetChatSessionArchived
		handler/comment.go:UpdateComment
		handler/comment.go:deleteCommentWith
		handler/doc.go:DeleteDoc
		handler/doc.go:MoveDoc
		handler/doc.go:MoveDocFolder
		handler/doc_comment.go:DeleteDocComment
		handler/issue.go:deleteIssuesAndCollectAttachmentURLs
		handler/issue.go:updateIssueAndRuns
		handler/issue_cancel_runs.go:applyIssueCancelRuns
		handler/issue_unclaimed_runs.go:cancelUnclaimedRuns
		handler/issue_workflow_entry.go:stopPATPreviousAssigneeRuns
		handler/pr_auto_complete.go:moveIssueFromPullRequests
		handler/project.go:UpdateProject
		handler/project.go:closeProjectChatTx
		handler/project_archive.go:ArchiveProject
		handler/project_workbench.go:bindOrSwapProjectLeadAgentTx
		handler/qoder_disconnect.go:stopQoderForDisconnect
		handler/runtime.go:DeleteAgentRuntime
		handler/runtime.go:UnbindAgentsAndDeleteRuntime
		handler/runtime_profile.go:DeleteRuntimeProfile
		handler/runtime_profile_binding.go:bindRuntimeProfileMachine
		handler/runtime_sharing.go:applyRuntimeAccessRevocationWithOpts
		handler/workspace_revoke.go:revokeMember
		handler/workspace_settings_review.go:dispatchWorkspaceSettingsReview
		service/chat_session_delete.go:deleteChatSession
		service/issue_wakeup.go:Disable
		service/issue_wakeup.go:StopClosedIssueWakeups
		service/issue_wakeup.go:dispatch
		service/issue_wakeup.go:save
		service/issue_wakeup_manage.go:Delete
		service/issue_wakeup_system.go:UpdateChildDoneRule
		service/member_departure.go:retireMemberAssets
		service/runtime_teardown.go:TeardownRuntime
		service/task.go:CancelIssueRunsByUser
		service/task.go:CancelQueuedChatTasks
		service/task.go:CancelTaskWithResult
		service/task.go:CancelTasksForAgent
		service/task.go:CancelTasksForIssueTx
		service/task.go:CancelUnclaimedAssignmentTasksTx
		service/task.go:RerunIssue
		service/task.go:cancelSupersededDeferredRetries
		service/task.go:cancelTasksForArchivedAgent
		service/task_reassign.go:ReassignQueuedIssueTask
	`)
	var gotCallers []string
	// The generated queries above and any inline production SQL are the two
	// application entry points. Test fixtures may write historical state.
	if err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && path == filepath.Join("..", "testutil") {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if writesCancelled(string(body)) {
			got = append(got, path)
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, body, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			found := false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if found {
					return false
				}
				if call, ok := node.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && slices.Contains(callerWriters, sel.Sel.Name) {
						found = true
					}
				}
				return true
			})
			if found {
				rel, err := filepath.Rel("..", path)
				if err != nil {
					return err
				}
				gotCallers = append(gotCallers, rel+":"+fn.Name.Name)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(want, got) {
		t.Fatalf("cancellation writers changed: got %v, want %v", got, want)
	}

	slices.Sort(gotCallers)
	if !slices.Equal(wantCallers, gotCallers) {
		t.Errorf("cancellation callers changed; check authenticated context and rollback for each route:\ngot %v\nwant %v", gotCallers, wantCallers)
	}

	checkCancellationAuthDispatches(t)

	// Check the live migrated schema, so every inventoried UPDATE is guarded
	// regardless of which service or query called it. Route tests check that
	// user mutations supply the caller in their own transaction.
	const triggerType = 17 // row-level AFTER UPDATE (TRIGGER_TYPE_ROW | TRIGGER_TYPE_UPDATE)
	if dbfx.Count(t, `SELECT count(*) FROM pg_trigger t
		JOIN pg_proc f ON f.oid=t.tgfoid
		WHERE t.tgrelid='agent_task_queue'::regclass AND t.tgname='guard_pat_run_cancellation'
		AND t.tgenabled IN ('O', 'A') AND t.tgtype=$1 AND f.proname='guard_pat_run_cancellation'`, triggerType) != 1 {
		t.Fatal("all cancellation writers must pass through the enabled guard")
	}
}

// The writer list shares one database trigger. Check the HTTP entry points at
// the other end of the path, including cache hits and the isolated pilot branch.
func checkCancellationAuthDispatches(t *testing.T) {
	t.Helper()
	for _, auth := range []struct {
		file, binder string
		branches     int
	}{
		{"auth.go", "WithPrincipal", 4},
		{"daemon_auth.go", "WithDaemonPrincipal", 6},
	} {
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, filepath.Join("..", "middleware", auth.file), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		dispatches := 0
		ast.Inspect(file, func(node ast.Node) bool {
			block, ok := node.(*ast.BlockStmt)
			if !ok {
				return true
			}
			bound := false
			for _, stmt := range block.List {
				// A stamp in a nested conditional cannot authenticate the
				// enclosing block's dispatch.
				ast.Inspect(stmt, func(node ast.Node) bool {
					if _, nested := node.(*ast.BlockStmt); nested {
						return false
					}
					call, ok := node.(*ast.CallExpr)
					if ok {
						if id, ok := call.Fun.(*ast.Ident); ok && id.Name == auth.binder {
							bound = true
						}
					}
					return true
				})
				expr, ok := stmt.(*ast.ExprStmt)
				if !ok {
					continue
				}
				call, ok := expr.X.(*ast.CallExpr)
				if !ok {
					continue
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ServeHTTP" {
					dispatches++
					if !bound {
						t.Errorf("%s dispatches without an authenticated caller", files.Position(call.Pos()))
					}
				}
			}
			return true
		})
		if dispatches != auth.branches {
			t.Errorf("%s has %d authenticated dispatches, want %d", auth.file, dispatches, auth.branches)
		}
	}
}
