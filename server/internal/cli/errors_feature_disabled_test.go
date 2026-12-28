package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestFeatureDisabledMessage(t *testing.T) {
	off := &HTTPError{StatusCode: 403, Body: `{"error":"Plugin management is not enabled","code":"plugin_api_disabled"}`}
	if got := FormatError(off, false); got != "Plugin management is not enabled" {
		t.Errorf("feature off: got %q", got)
	}
	denied := &HTTPError{StatusCode: 403, Body: `{"error":"private detail","code":"skill_access_denied"}`}
	if got := FormatError(denied, false); strings.Contains(got, "private detail") {
		t.Errorf("other 403 leaked the server message: %q", got)
	}
}

// Every code the handlers pass to writeFeatureDisabled must be in
// featureDisabledCodes. If a new code's message could confirm that a private
// resource exists, do not add it: skip it here, with the reason next to it.
func TestFeatureDisabledCodesMatchHandlers(t *testing.T) {
	paths, err := filepath.Glob("../handler/*.go")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no handler sources: %v", err)
	}
	fset := token.NewFileSet()
	consts := map[string]ast.Expr{}
	var codes []ast.Expr
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for i := range min(len(n.Names), len(n.Values)) {
					consts[n.Names[i].Name] = n.Values[i]
				}
			case *ast.CallExpr:
				if fn, ok := n.Fun.(*ast.Ident); ok && fn.Name == "writeFeatureDisabled" {
					codes = append(codes, n.Args[1])
				}
			}
			return true
		})
	}
	if len(codes) == 0 {
		t.Fatal("found no writeFeatureDisabled calls")
	}
	for _, expr := range codes {
		if id, ok := expr.(*ast.Ident); ok && consts[id.Name] != nil {
			expr = consts[id.Name]
		}
		lit, ok := expr.(*ast.BasicLit)
		if !ok {
			t.Errorf("%s: writeFeatureDisabled code must be a string literal or constant", fset.Position(expr.Pos()))
			continue
		}
		code, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatal(err)
		}
		if !featureDisabledCodes[code] {
			t.Errorf("%s: add %q to featureDisabledCodes in errors.go", fset.Position(lit.Pos()), code)
		}
	}
}
