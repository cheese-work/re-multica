package service

import (
	"bytes"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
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

// Any new pre-claim continue must be classified here and in the slot
// report. Check the poller itself, even if no protocol code was added.
func TestCapacityClaimGates(t *testing.T) {
	files := token.NewFileSet()
	f, err := parser.ParseFile(files, "../daemon/daemon.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	gates := map[string]int{
		"len(runtimeIDs) == 0": 1, // no registered runtime
		"reason != \"\"":       1, // protocol.ClaimPause
		"!acquired":            2, // slot count
		"reserved := len(d.drainPeerTasks()); reserved > 0": 1, // draining
		"!d.tryEnterClaim()": 1, // update barrier
		"len(slots) == 0":    1, // disk reservation (protocol.LowDisk)
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "runBatchPoller" {
			continue
		}
		for _, stmt := range fn.Body.List {
			loop, ok := stmt.(*ast.ForStmt)
			if !ok {
				continue
			}
			for _, step := range loop.Body.List {
				var src bytes.Buffer
				if err := format.Node(&src, files, step); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(src.String(), "d.claimUnheld(") {
					break
				}
				ast.Inspect(step, func(n ast.Node) bool {
					if jump, ok := n.(*ast.BranchStmt); ok && jump.Tok == token.CONTINUE {
						gate, _, _ := strings.Cut(strings.TrimPrefix(src.String(), "if "), " {")
						gates[gate]--
					}
					return true
				})
			}
		}
	}
	for gate, count := range gates {
		if count != 0 {
			t.Errorf("classify claim gate %q in daemon slots and server policy", gate)
		}
	}
}
