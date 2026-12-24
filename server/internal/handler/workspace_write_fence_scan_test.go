package handler

// This file must stay free of other package symbols: scripts/prepush.mjs runs
// it on its own, without the package's TestMain or a database.

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// workspaceFencedTables are the tables whose workspace_id the legacy
// <table>_workspace_id_fkey foreign keys checked until migrations 908-935
// dropped them (MUL-11574). Every insert into one of them takes the workspace
// write fence documented on LockWorkspaceForDelete, which is what keeps a
// write from landing in a workspace teardown has already swept.
var workspaceFencedTables = []string{
	"activity_log", "agent", "agent_runtime", "attachment", "autopilot",
	"chat_session", "comment", "comment_reaction", "daemon_token", "feedback",
	"github_installation", "github_pull_request", "inbox_item", "issue",
	"issue_label", "issue_reaction", "lark_binding_token", "lark_installation",
	"member", "notification_preference", "pinned_item", "project",
	"project_resource", "skill", "squad", "task_token", "webhook_delivery",
	"workspace_invitation",
}

// workspaceFenceExemptions are inserts fenced through another row that
// teardown locks before it deletes their table. Each must say which.
var workspaceFenceExemptions = map[string]string{
	// Both lock the comment's issue in the same statement (touched_issue).
	// Teardown locks every issue of the workspace FOR UPDATE before deleting
	// comments, and issues are themselves fenced, so no issue can appear.
	"CreateComment":        "issue row lock",
	"CreateTaskSupplement": "issue row lock",
}

var (
	sqlLineComment      = regexp.MustCompile(`--[^\n]*`)
	workspaceFenceQuery = regexp.MustCompile(`(?is)FROM\s+workspace\b[^;]*?\bFOR\s+KEY\s+SHARE\b`)
)

func workspaceFencedInsert() *regexp.Regexp {
	return regexp.MustCompile(`(?i)\bINSERT\s+INTO\s+(?:public\.)?"?(` +
		strings.Join(workspaceFencedTables, "|") + `)"?[\s(]`)
}

// TestWorkspaceScopedInsertsTakeTheWorkspaceFence keeps every write into a
// workspace-owned table on the workspace write fence. A new insert that
// forgets it would only show up as orphaned rows after a teardown raced it.
func TestWorkspaceScopedInsertsTakeTheWorkspaceFence(t *testing.T) {
	insert := workspaceFencedInsert()
	queryDir := filepath.Join("..", "..", "pkg", "db", "queries")
	files, err := filepath.Glob(filepath.Join(queryDir, "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("list query files: %v (found %d)", err, len(files))
	}

	var unfenced []string
	covered := map[string]bool{}
	exempted := map[string]bool{}
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		blocks := strings.Split(string(source), "-- name: ")
		for _, block := range blocks[1:] {
			name, body, _ := strings.Cut(block, "\n")
			name, _, _ = strings.Cut(name, " ")
			body = sqlLineComment.ReplaceAllString(body, "")
			for _, match := range insert.FindAllStringSubmatch(body, -1) {
				table := match[1]
				covered[table] = true
				if _, ok := workspaceFenceExemptions[name]; ok {
					exempted[name] = true
					continue
				}
				if !workspaceFenceQuery.MatchString(body) {
					unfenced = append(unfenced, filepath.Base(file)+": "+name+" inserts into "+table)
				}
			}
		}
	}
	sort.Strings(unfenced)
	for _, entry := range unfenced {
		t.Errorf("%s without the workspace write fence (see LockWorkspaceForDelete)", entry)
	}
	for name := range workspaceFenceExemptions {
		if !exempted[name] {
			t.Errorf("exemption %s no longer matches an insert; remove it", name)
		}
	}
	// A scan that finds nothing proves nothing: most tables must be written
	// somewhere. The two lark tables are legacy and have no writer left.
	for _, table := range workspaceFencedTables {
		if !covered[table] && table != "lark_installation" && table != "lark_binding_token" {
			t.Errorf("no insert into %s found; the scan is not seeing its writer", table)
		}
	}
}

// TestWorkspaceScopedTablesHaveNoRawInserts keeps writes into those tables in
// the query files, where the test above can see them.
func TestWorkspaceScopedTablesHaveNoRawInserts(t *testing.T) {
	insert := workspaceFencedInsert()
	root := filepath.Join("..", "..")
	var raw []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "generated" || d.Name() == "migrations" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, match := range insert.FindAllStringSubmatch(string(source), -1) {
			raw = append(raw, path+": "+match[1])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range raw {
		t.Errorf("raw INSERT outside pkg/db/queries: %s; write it as a fenced query", entry)
	}
}
