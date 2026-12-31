package gitguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// allowedGitStarters are the functions outside this package that may start Git
// themselves, each with the reason a run cannot steer it. Everything else goes
// through Command.
var allowedGitStarters = map[string]string{
	"gc_git_origin.go:git":                    "disposable, daemon-owned directory with only an isolated network remote URL",
	"gc.go:runGitCommandWithEnvContext":       "only shared clones, after CheckRepository",
	"repocache/cache.go:newGitCommandContext": "called through guardedGitCommand, which sends checkouts to Command",
	"execenv/worktree_git.go:gitCommand":      "sends a run's worktree to Command; the rest is the user's repository",
}

// TestDaemonStartsGitThroughGitguard fails when daemon code starts Git in a new
// place. If the directory is one a run can write, use Command. If it never is,
// add the function above and say why.
func TestDaemonStartsGitThroughGitguard(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, ".."+string(filepath.Separator)))
		if d.IsDir() {
			if rel == "gitguard" || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, name := range gitStarters(t, src) {
			key := rel + ":" + name
			seen[key] = true
			if allowedGitStarters[key] == "" {
				t.Errorf("%s starts git itself; a run may control that directory, so use gitguard.Command", key)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key := range allowedGitStarters {
		if !seen[key] {
			t.Errorf("%s no longer starts git; remove it from allowedGitStarters", key)
		}
	}
}

// gitStarters lists the functions in src that name the git program in a call to
// exec.Command, exec.CommandContext or exec.LookPath, or in an exec.Cmd.
func gitStarters(t *testing.T, src []byte) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "src.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Constants and variables holding "git" count as the literal does.
	names := map[string]bool{}
	isGit := func(e ast.Expr) bool {
		switch e := e.(type) {
		case *ast.Ident:
			return names[e.Name]
		case *ast.BasicLit:
			value, err := strconv.Unquote(e.Value)
			base := strings.TrimSuffix(value[strings.LastIndexAny(value, `/\`)+1:], ".exe")
			return err == nil && e.Kind == token.STRING && base == "git"
		}
		return false
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			for i, v := range n.Values {
				if i < len(n.Names) && isGit(v) {
					names[n.Names[i].Name] = true
				}
			}
		case *ast.AssignStmt:
			for i, v := range n.Rhs {
				if id, ok := n.Lhs[min(i, len(n.Lhs)-1)].(*ast.Ident); ok && isGit(v) {
					names[id.Name] = true
				}
			}
		}
		return true
	})
	isExec := func(e ast.Expr, want ...string) bool {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := sel.X.(*ast.Ident)
		for _, name := range want {
			if ok && pkg.Name == "exec" && sel.Sel.Name == name {
				return true
			}
		}
		return false
	}
	var found []string
	for _, decl := range file.Decls {
		name := "package level"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			name = fn.Name.Name
		}
		starts := false
		ast.Inspect(decl, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if isExec(n.Fun, "Command", "CommandContext", "LookPath") {
					for _, arg := range n.Args[:min(2, len(n.Args))] {
						starts = starts || isGit(arg)
					}
				}
			case *ast.CompositeLit:
				if isExec(n.Type, "Cmd") {
					for _, elt := range n.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							starts = starts || isGit(kv.Value)
						}
					}
				}
			}
			return true
		})
		if starts {
			found = append(found, name)
		}
	}
	return found
}

func TestGitStarters(t *testing.T) {
	t.Parallel()
	const src = `package p
const program = "git"
func literal() { exec.Command("git", "status") }
func withContext() { exec.CommandContext(ctx, "/usr/bin/git") }
func constant() { exec.Command(program) }
func variable() { bin := "git.exe"; exec.Command(bin) }
func composite() { _ = exec.Cmd{Path: "git"} }
func lookup() { exec.LookPath("git") }
func other() { exec.Command("gh", "git", "git") }
`
	got := strings.Join(gitStarters(t, []byte(strings.Replace(src, `"gh", "git", "git"`, `"gh", "pr", "git"`, 1))), " ")
	if want := "literal withContext constant variable composite lookup"; got != want {
		t.Errorf("gitStarters = %q, want %q", got, want)
	}
}
