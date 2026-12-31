package service

import (
	"github.com/multica-ai/multica/server/pkg/protocol"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

// Every wire code in the claim pause declaration needs an explicit policy.
// An old daemon reports no code and a future code must never trigger a move.
func TestCapacityClaimPauseContract(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "../../pkg/protocol/restart.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	policy := map[string]bool{"low_disk": true, "low_memory": true, "update_hold": false}
	for _, decl := range f.Decls {
		d, ok := decl.(*ast.GenDecl)
		if !ok || d.Tok != token.CONST {
			continue
		}
		for _, spec := range d.Specs {
			v := spec.(*ast.ValueSpec)
			if v.Type == nil || v.Type.(*ast.Ident).Name != "ClaimPause" {
				continue
			}
			code, err := strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
			want, known := policy[code]
			r := RuntimeSlotReport{Active: 1, Max: 1, Reason: protocol.ClaimPause(code), PausedSeconds: 180}
			if err != nil || !known || r.spillable() != want {
				t.Errorf("missing or incorrect server policy for %q", code)
			}
			delete(policy, code)
		}
	}
	if len(policy) > 0 {
		t.Fatalf("unreported gates: %v", policy)
	}
}
