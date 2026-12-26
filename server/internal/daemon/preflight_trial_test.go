package daemon

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSilentPreflightGateAndIsolation(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(dir, "logs")
	t.Setenv("MULTICA_PREFLIGHT_LOG_DIR", logs)
	marker := filepath.Join(dir, "called")
	// The public process seam: assert launch arguments and task-only env.
	runner := filepath.Join(dir, "python3")
	source := `#!/bin/sh
[ -z "$PREFLIGHT_HOST_SECRET$MULTICA_PREFLIGHT_LOG_DIR" ] || exit 1
[ "$2 $3 $4" = "record issue task" ] || exit 2
[ "$5" = "$START" ] && [ "$6" = "$END" ] || exit 3
printf called > "$MARKER"
printf '{"issue":"issue","task":"task","phase":"before_provider_turn","start":"%s","end":"%s","report":{"observations":[]}}\n' "$START" "$END"
`
	if err := os.WriteFile(runner, []byte(source), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("MULTICA_PREFLIGHT_SCRIPT", filepath.Join(dir, "trial.py"))
	t.Setenv("MULTICA_PREFLIGHT_PROJECT", "project")
	t.Setenv("MULTICA_PREFLIGHT_START", "2027-01-01T00:00:00Z")
	t.Setenv("MULTICA_PREFLIGHT_UNTIL", "2027-01-08T00:00:00Z")
	t.Setenv("PREFLIGHT_HOST_SECRET", "must-not-inherit")
	now, _ := time.Parse(time.RFC3339, "2027-01-02T00:00:00Z")
	env := map[string]string{"START": os.Getenv("MULTICA_PREFLIGHT_START"), "END": os.Getenv("MULTICA_PREFLIGHT_UNTIL"), "MARKER": marker}
	if err := silentPreflight(context.Background(), "other-project", "issue", "task", work, env, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("wrong project ran")
	}
	if err := silentPreflight(context.Background(), "project", "issue", "task", work, env, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(logs, "project_issue.json")); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("complete private host log missing", err)
	}
	os.Remove(marker)
	if err := silentPreflight(context.Background(), "project", "issue", "task", work, env, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("retry reran preflight")
	}
	if err := silentPreflight(context.Background(), "project", "issue", "task", work, env, now.Add(7*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("expired trial ran")
	}
	t.Setenv("MULTICA_PREFLIGHT_SCRIPT", "relative.py")
	if err := silentPreflight(context.Background(), "project", "issue", "task", work, env, now); err == nil {
		t.Fatal("relative script accepted")
	}
}

func TestPreflightCallBeforeProviderTurn(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "daemon.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var probe, turn token.Pos
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "runTask" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "silentPreflight" {
				probe = call.Pos()
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "executeAndDrain" && turn == token.NoPos {
				turn = call.Pos()
			}
			return true
		})
	}
	if probe == token.NoPos || turn == token.NoPos || probe >= turn {
		t.Fatal("runTask must call silentPreflight before the first provider turn")
	}
}

func TestSilentPreflightInvalidOutputLeavesNoRecord(t *testing.T) {
	for _, body := range []string{"printf broken", "printf '{\"issue\":\"wrong\"}'", "exit 2", "exit 0"} {
		t.Run(body, func(t *testing.T) {
			dir := t.TempDir()
			work, logs := filepath.Join(dir, "work"), filepath.Join(dir, "logs")
			if err := os.Mkdir(work, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "python3"), []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			t.Setenv("MULTICA_PREFLIGHT_SCRIPT", filepath.Join(dir, "trial.py"))
			t.Setenv("MULTICA_PREFLIGHT_PROJECT", "project")
			t.Setenv("MULTICA_PREFLIGHT_LOG_DIR", logs)
			t.Setenv("MULTICA_PREFLIGHT_START", "2027-01-01T00:00:00Z")
			t.Setenv("MULTICA_PREFLIGHT_UNTIL", "2027-01-08T00:00:00Z")
			now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
			err := silentPreflight(context.Background(), "project", "issue", "task", work, nil, now)
			if (err == nil) != (body == "exit 0") {
				t.Fatalf("unexpected result: %v", err)
			}
			entries, err := os.ReadDir(logs)
			if err != nil || len(entries) != 0 {
				t.Fatal("failed/skipped observation left files", err)
			}
		})
	}
}
