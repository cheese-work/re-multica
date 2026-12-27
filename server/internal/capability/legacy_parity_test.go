package capability

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Replay the role dimension of legacy server predicates. Resource/actor
// predicates remain at their existing call sites and are not relaxed by Can.
func TestLegacyServerRoleParity(t *testing.T) {
	roles := []string{"owner", "admin", "member", "guest"}
	resource := Resource{Visible: true, Listed: true}
	checks := 0
	check := func(where string, allowed []string, inverted bool) {
		checks++
		for _, role := range roles {
			mask := ""
			for _, candidate := range roles {
				if slices.Contains(allowed, candidate) {
					mask += string(candidate[0])
				}
			}
			var got bool
			switch mask {
			case "o":
				got = Can(role, WorkspaceDelete, resource)
			case "a":
				got = Can(role, AppRequestManage, resource) && !Can(role, WorkspaceDelete, resource)
			case "m":
				got = Can(role, TokenCreate, resource) && !Can(role, AppRequestManage, resource)
			case "g":
				got = Can(role, WorkspaceRead, resource) && !Can(role, TokenCreate, resource)
			case "oa":
				action := AppRequestManage
				for fragment, capability := range map[string]Capability{"agent": AgentManageAny, "runtime": RuntimeManageAny, "doc": DocDeleteAny, "issue_delete": IssueDeleteAny, "wakeup": WakeupManageAny, "skill": SkillManageAny, "billing": BillingManage, "workflow": WorkflowManage} {
					if strings.Contains(where, fragment) {
						action = capability
						break
					}
				}
				got = Can(role, action, resource)
			case "am":
				got = Can(role, TokenCreate, resource) && !Can(role, WorkspaceDelete, resource)
			case "oam":
				got = Can(role, TokenCreate, resource)
			case "oamg":
				got = Can(role, WorkspaceRead, resource)
			default:
				t.Fatalf("unclassified role predicate %s: %v", where, allowed)
			}
			want := slices.Contains(allowed, role)
			if inverted {
				got = !got
				want = !want
			}
			if got != want {
				t.Errorf("%s: %s parity", where, role)
			}
		}
	}
	root := "../.."
	sqlRoles := regexp.MustCompile(`(?i)\brole\s*(?:IN\s*\(([^)]+)\)|(?:=|<>|!=)\s*'([^']+)')`)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "generated" || d.Name() == "migrations" || d.Name() == "capability") {
			return filepath.SkipDir
		}
		if d.IsDir() || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if strings.HasSuffix(path, ".sql") {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, match := range sqlRoles.FindAllStringSubmatch(string(raw), -1) {
				var allowed []string
				for _, role := range roles {
					if strings.Contains(match[0], "'"+role+"'") {
						allowed = append(allowed, role)
					}
				}
				if len(allowed) > 0 {
					check(path, allowed, strings.Contains(match[0], "<>") || strings.Contains(match[0], "!="))
				}
			}
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				name := ""
				switch f := node.Fun.(type) {
				case *ast.Ident:
					name = f.Name
				case *ast.SelectorExpr:
					name = f.Sel.Name
				}
				if !strings.Contains(strings.ToLower(name), "role") {
					return true
				}
				var allowed []string
				for _, arg := range node.Args {
					if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						v, _ := strconv.Unquote(lit.Value)
						if slices.Contains(roles, v) {
							allowed = append(allowed, v)
						}
					}
				}
				if len(allowed) > 0 {
					check(path, allowed, false)
				}
			case *ast.BinaryExpr:
				if node.Op != token.EQL && node.Op != token.NEQ {
					return true
				}
				var operands bytes.Buffer
				if err := format.Node(&operands, token.NewFileSet(), node); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(strings.ToLower(operands.String()), "role") {
					return true
				}
				for _, expr := range []ast.Expr{node.X, node.Y} {
					if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						value, _ := strconv.Unquote(lit.Value)
						if slices.Contains(roles, value) {
							check(path, []string{value}, node.Op == token.NEQ)
						}
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checks == 0 {
		t.Fatal("no legacy predicates found")
	}
	t.Logf("replayed %d legacy role predicates across four built-in roles", checks)
}
