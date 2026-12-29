package capability

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every inventory row pins the actual source check to one action and a frozen
// role oracle. Source drift fails closed: it cannot silently choose another
// action with the same role set. Actor/resource conditions stay at callers;
// non-authorization uses are explicitly classified instead of granting access.
type serverCheck struct {
	Path, Source, Capability, Roles, Invariant string
	Occurrence                                 int
}

// Resolve a frozen source occurrence in the current tree. Line numbers are only
// diagnostics: unrelated insertions must not change a capability binding.
func (check serverCheck) resolve(source string) (int, error) {
	lines := strings.Split(source, "\n")
	expected := strings.Split(check.Source, "\n")
	occurrence := 0
	for i := 0; i+len(expected) <= len(lines); i++ {
		match := true
		for j, line := range expected {
			if strings.TrimSpace(lines[i+j]) != line {
				match = false
				break
			}
		}
		if match {
			occurrence++
			if occurrence == check.Occurrence {
				return i + 1, nil
			}
		}
	}
	return 0, fmt.Errorf("%s: missing source occurrence %d: review its explicit capability binding", check.Path, check.Occurrence)
}

// Discover role predicates independently of the action table. New/unmapped
// predicates must fail even if someone also updates the general source baseline.
func TestServerCheckCoverage(t *testing.T) {
	raw, err := os.ReadFile("server_checks_test.json")
	if err != nil {
		t.Fatal(err)
	}
	var checks []serverCheck
	if err := json.Unmarshal(raw, &checks); err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, check := range checks {
		raw, err := os.ReadFile(filepath.Join("../../..", check.Path))
		if err != nil {
			t.Fatal(err)
		}
		line, err := check.resolve(string(raw))
		if err != nil {
			t.Fatal(err)
		}
		for i := range strings.Split(check.Source, "\n") {
			covered[fmt.Sprintf("%s:%d", check.Path, line+i)] = true
		}
	}
	root := "../../.."
	check := func(path string, line int) {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("%s:%d", filepath.ToSlash(rel), line)
		if !covered[key] {
			t.Errorf("unmapped server role check %s", key)
		}
	}
	scanServerChecks(t, root, check)
}

func scanServerChecks(t *testing.T, root string, check func(string, int)) {
	t.Helper()
	roleValue := regexp.MustCompile(`(?i)^["'](?:owner|admin|member|guest)["']$|^(?:projectaccess\.)?RoleGuest$`)
	sqlRole := regexp.MustCompile(`(?i)\brole\s*(?:IN\s*\(\s*'(?:owner|admin|member|guest)'|(?:=|<>|!=)\s*'(?:owner|admin|member|guest)')`)
	err := filepath.WalkDir(filepath.Join(root, "server"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "generated" || d.Name() == "capability" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if !strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, ".sql") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "//") && !strings.HasPrefix(strings.TrimSpace(line), "--") && sqlRole.MatchString(line) {
				check(path, i+1)
			}
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, data, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.BinaryExpr:
				if node.Op != token.EQL && node.Op != token.NEQ {
					break
				}
				text := func(expr ast.Expr) string {
					return string(data[fset.Position(expr.Pos()).Offset:fset.Position(expr.End()).Offset])
				}
				x, y := text(node.X), text(node.Y)
				if (strings.Contains(strings.ToLower(x), "role") && roleValue.MatchString(y)) || (strings.Contains(strings.ToLower(y), "role") && roleValue.MatchString(x)) {
					check(path, fset.Position(node.Pos()).Line)
				}
			case *ast.CallExpr:
				name := ""
				switch f := node.Fun.(type) {
				case *ast.Ident:
					name = f.Name
				case *ast.SelectorExpr:
					name = f.Sel.Name
				}
				switch name {
				case "roleAllowed", "IsGuestRole", "IsManagerRole", "IsWorkspaceAdmin", "requireWorkspaceRole", "requireWorkspaceCapability", "resolveDeletionActor", "RequireWorkspaceRole", "RequireWorkspaceRoleFromURL", "RequireWorkspaceCapability", "RequireWorkspaceCapabilityFromURL":
					check(path, fset.Position(node.Pos()).Line)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLegacyServerRoleParity(t *testing.T) {
	raw, err := os.ReadFile("server_checks_test.json")
	if err != nil {
		t.Fatal(err)
	}
	var checks []serverCheck
	if err := json.Unmarshal(raw, &checks); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	actions := 0
	for _, check := range checks {
		key := fmt.Sprintf("%s:%s:%d:%s", check.Path, check.Source, check.Occurrence, check.Capability)
		if seen[key] {
			t.Fatalf("duplicate check %s", key)
		}
		seen[key] = true
		t.Run(key, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("../../..", check.Path))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := check.resolve(string(raw)); err != nil {
				t.Fatal(err)
			}
			if check.Invariant != "" {
				if check.Capability != "" || check.Roles != "" {
					t.Fatal("invariant must not grant access")
				}
				return
			}
			actions++
			if _, ok := definitions[Capability(check.Capability)]; !ok {
				t.Fatalf("unmapped capability %q", check.Capability)
			}
			if check.Roles == "" {
				t.Fatal("missing independent role oracle")
			}
			for i, role := range []string{"owner", "admin", "member", "guest"} {
				want := strings.ContainsRune(check.Roles, rune("OAMG"[i]))
				if got := Can(role, Capability(check.Capability), Resource{Visible: true, Listed: true, Owned: true}); got != want {
					t.Errorf("%s/%s = %v, legacy role check wants %v", check.Capability, role, got, want)
				}
			}
		})
	}
	if actions == 0 {
		t.Fatal("no action bindings")
	}
	t.Logf("verified %d inventory entries: %d action bindings across four built-in roles; %d invariants", len(checks), actions, len(checks)-actions)
}

func TestSquadScopes(t *testing.T) {
	r := Resource{Visible: true, Listed: true, Owned: true}
	if Can("member", "squad.manage", r) {
		t.Fatal("removed ambiguous squad grant remains")
	}
	if Can("member", "squad.manage.any", r) {
		t.Fatal("member can manage another creator's squad")
	}
	if Can("member", "squad.create", r) {
		t.Fatal("member can create a squad")
	}
	if !Can("admin", "squad.manage.any", r) {
		t.Fatal("legacy squad manager refused")
	}
}

func TestServerCheckSourceOccurrence(t *testing.T) {
	check := serverCheck{Path: "sample.go", Source: `if role == "admin" {`, Occurrence: 2}
	source := "if role == \"admin\" {\n}\nif role == \"admin\" {\n}"
	for _, prefix := range []string{"", "// unrelated insertion\n\n"} {
		line, err := check.resolve(prefix + source)
		if err != nil || line != 3+strings.Count(prefix, "\n") {
			t.Fatalf("inserted line changed occurrence: line=%d err=%v", line, err)
		}
	}
	for _, changed := range []string{`if role == "admin" {`, strings.ReplaceAll(source, `"admin"`, `"member"`)} {
		if _, err := check.resolve(changed); err == nil {
			t.Fatal("missing or changed occurrence accepted")
		}
	}
}

func TestServerMigrationDiscovery(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "server/migrations")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "999999_policy.up.sql")
	for _, source := range []string{"SELECT role = 'admin' FROM member;", "CREATE OR REPLACE FUNCTION policy() RETURNS bool LANGUAGE sql AS $$ SELECT role IN ('owner', 'admin') FROM member $$;"} {
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		var found []string
		scanServerChecks(t, root, func(path string, line int) { found = append(found, fmt.Sprintf("%s:%d", path, line)) })
		if len(found) != 1 || found[0] != path+":1" {
			t.Fatalf("migration not discovered: %v", found)
		}
	}
}
