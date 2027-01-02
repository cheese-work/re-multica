package handler

import (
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
	// The generated queries above and any inline production SQL are the two
	// application entry points. Test fixtures may write historical state.
	if err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err == nil && writesCancelled(string(body)) {
			got = append(got, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(want, got) {
		t.Fatalf("cancellation writers changed: got %v, want %v", got, want)
	}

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
