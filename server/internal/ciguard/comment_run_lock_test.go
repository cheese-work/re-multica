package ciguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Keeping the mutation allowlist narrow makes new queries and new callers
// explicit. Whole-container teardown and existing tombstone pruning are
// intentional exceptions. Reactions, pins and resolution are metadata.
func TestCommentContentWritesUseRunLock(t *testing.T) {
	const server = "../.."
	guarded := map[string]string{
		"UpdateComment":             "internal/handler/comment.go:UpdateComment",
		"RewriteComment":            "internal/handler/comment.go:RewriteComment",
		"TombstoneComment":          "internal/handler/comment.go:deleteCommentWith",
		"DeleteLeafComment":         "internal/handler/comment.go:deleteCommentWith",
		"ReplaceCommentAttachments": "internal/handler/comment.go:UpdateComment",
		"DeleteAttachment":          "internal/handler/file.go:DeleteAttachment",
	}
	exceptions := map[string]bool{
		"DeleteReplylessCommentTombstone": true,
		"DeleteIssueDependents":           true,
		"DeleteWorkspaceComments":         true,
	}
	name := regexp.MustCompile(`(?m)^-- name: (\w+) :\w+\s*`)
	edit := regexp.MustCompile(`(?is)\bUPDATE\s+comment\b[^;]*?\bSET\s+[^;]*?\b(content|deleted_at)\s*=`)
	remove := regexp.MustCompile(`(?i)\bDELETE\s+FROM\s+comment\b`)
	paths, err := filepath.Glob(filepath.Join(server, "pkg/db/queries/*.sql"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("locate comment queries: %v", err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		parts := name.Split(string(data), -1)
		for i, match := range name.FindAllStringSubmatch(string(data), -1) {
			query := match[1]
			if (edit.MatchString(parts[i+1]) || remove.MatchString(parts[i+1])) && guarded[query] == "" && !exceptions[query] {
				t.Errorf("%s: %s changes comment content or deletes a comment. Route it through the run lock.", path, query)
			}
		}
	}
	counts := map[string]int{}
	for _, root := range []string{"cmd", "internal", "ee"} {
		err := filepath.WalkDir(filepath.Join(server, root), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "testdata" || d.Name() == "testutil") {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(server, path)
			if err != nil {
				return err
			}
			set := token.NewFileSet()
			file, err := parser.ParseFile(set, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				site := rel + ":" + fn.Name.Name
				usesGuard := false
				var writes []string
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
						value, _ := strconv.Unquote(literal.Value)
						if edit.MatchString(value) || remove.MatchString(value) {
							t.Errorf("%s contains an inline comment mutation, use the guarded query path", site)
						}
					}
					call, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					switch callee := call.Fun.(type) {
					case *ast.Ident:
						usesGuard = usesGuard || callee.Name == "guardCommentRunMutation"
					case *ast.SelectorExpr:
						if guarded[callee.Sel.Name] != "" {
							writes = append(writes, callee.Sel.Name)
						}
					}
					return true
				})
				for _, query := range writes {
					if query == "RewriteComment" && site == "ee/secretscan/handler.go:Redact" {
						continue // calls the guarded handler wrapper
					}
					if query == "DeleteAttachment" && site == "internal/handler/comment_question_quality.go:refuseIncompleteQuestion" {
						continue // only unbound uploads, locked through deletion
					}
					if site != guarded[query] || !usesGuard {
						t.Errorf("%s calls %s outside its guarded mutation path", site, query)
					}
					counts[query]++
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for query := range guarded {
		want := 1
		if query == "UpdateComment" {
			want = 2
		}
		if counts[query] != want {
			t.Errorf("%s: %d mutation call sites, want %d", query, counts[query], want)
		}
	}
}
