package protocol

import (
	"encoding/json"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaimPauseHasLocalizedWarning(t *testing.T) {
	files := token.NewFileSet()
	source, err := parser.ParseFile(files, "restart.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	cfg := types.Config{}
	pkg, err := cfg.Check("protocol", files, []*ast.File{source}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var reasons []string
	for _, name := range pkg.Scope().Names() {
		if value, ok := pkg.Scope().Lookup(name).(*types.Const); ok && value.Type() == pkg.Scope().Lookup("ClaimPause").Type() {
			reasons = append(reasons, constant.StringVal(value.Val()))
		}
	}
	if len(reasons) == 0 {
		t.Fatal("no ClaimPause constants found")
	}
	locales, err := filepath.Glob("../../../packages/views/locales/*/runtimes.json")
	if err != nil || len(locales) == 0 {
		t.Fatalf("no runtime locales found: %v", err)
	}
	for _, path := range locales {
		t.Run(filepath.Base(filepath.Dir(path)), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var locale struct {
				Claims struct {
					Reason map[string]string
					Resume map[string]string
				} `json:"claim_pause"`
			}
			if err := json.Unmarshal(data, &locale); err != nil {
				t.Fatal(err)
			}
			for _, reason := range reasons {
				if strings.TrimSpace(locale.Claims.Reason[reason]) == "" || strings.TrimSpace(locale.Claims.Resume[reason]) == "" {
					t.Errorf("ClaimPause %q needs a visible reason and recovery message", reason)
				}
			}
		})
	}
}
