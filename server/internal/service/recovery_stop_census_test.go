package service

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlowRecoveryEnqueueCensus(t *testing.T) {
	type site struct{ file, function, call string }
	// The empty prerequisite entries are either guarded delegates or the
	// pre-existing timeout and review paths. New enqueue sites need a guard.
	expected := map[site]string{
		{"pr_ci_stall.go", "checkDraftCIStall", "queuePRStallFollowup"}:                            "",
		{"pr_merge_stall.go", "observeMergeStalls", "queuePRStallFollowup"}:                        "",
		{"pr_review_claim.go", "checkGitHubReviewClaim", "returnRedReviewToAuthor"}:                "",
		{"pr_review_claim.go", "checkGitHubReviewClaim", "returnReviewCIToAuthor"}:                 "",
		{"pr_review_claim.go", "returnReviewCIToAuthor", "returnReviewToAuthor"}:                   "",
		{"pr_review_claim.go", "returnReviewToAuthor", "EnqueueTaskForIssueWithHandoff"}:           "",
		{"pr_review_red_handback.go", "returnRedReviewToAuthor", "EnqueueTaskForIssueWithHandoff"}: "RecoveryAllowed",
		{"pr_stall_followup.go", "queuePRStallFollowup", "EnqueueTaskForIssueWithHandoff"}:         "RecoveryAllowed",
		{"issue_wakeup.go", "dispatch", "CreateWakeupTask"}:                                        "RecoveryAllowed",
	}
	knownFlags := map[string]bool{
		"pr_ci_stall.go": true, "pr_merge_stall.go": true, "pr_review_claim.go": true,
		"issue_wakeup_condition.go": true, "task_claim_requeue.go": true,
	}
	seen := make(map[site]bool)
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		file := entry.Name()
		if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		flagged := strings.Contains(string(src), `"MULTICA_FLOW_RECOVERY"`)
		if flagged && !knownFlags[file] {
			t.Errorf("new recovery flag consumer %s needs a Stop-path census entry", path)
		}
		if !flagged && !strings.HasPrefix(file, "pr_stall_") && file != "pr_review_red_handback.go" && file != "issue_wakeup.go" && file != "issue_wakeup_provider_route.go" {
			return nil
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
		if err != nil {
			return err
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			guarded := false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch target := call.Fun.(type) {
				case *ast.SelectorExpr:
					name = target.Sel.Name
				case *ast.Ident:
					name = target.Name
				}
				if name == "RecoveryAllowed" {
					guarded = true
				}
				key := site{file, fn.Name.Name, name}
				guard, inventoried := expected[key]
				enqueue := strings.Contains(name, "EnqueueTask") || strings.HasPrefix(name, "Create") && strings.HasSuffix(name, "Task")
				if !inventoried && !enqueue {
					return true
				}
				if !inventoried || seen[key] || guard != "" && !guarded {
					t.Errorf("enqueue %s:%s → %s needs its shared Stop guard and census entry", path, key.function, name)
				}
				seen[key] = true
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key := range expected {
		if !seen[key] {
			t.Errorf("stale recovery census entry: %+v", key)
		}
	}
}
