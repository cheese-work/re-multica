package testutil

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Keep every database-backed suite on the explicit opt-in path.
func TestDatabaseTestsHaveNoDefaultURL(t *testing.T) {
	_, source, _, _ := runtime.Caller(0)
	err := filepath.WalkDir(filepath.Join(filepath.Dir(source), "../.."), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, _ := strconv.Unquote(lit.Value)
			if strings.HasPrefix(value, "postgres://multica:"+"multica@localhost:5432/multica") {
				t.Errorf("%s: database tests must require DATABASE_URL instead of a default URL", path)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseURL(t *testing.T) {
	for _, value := range []string{"", " ", "\t\n"} {
		t.Run(strconv.Quote(value), func(t *testing.T) {
			t.Setenv("DATABASE_URL", value)
			defer func() {
				if got := recover(); got == nil || !strings.Contains(got.(string), "explicit DATABASE_URL") {
					t.Fatalf("missing diagnostic: %v", got)
				}
			}()
			DatabaseURL()
		})
	}
	t.Run("unset", func(t *testing.T) {
		t.Setenv("DATABASE_URL", "")
		os.Unsetenv("DATABASE_URL")
		defer func() {
			if recover() == nil {
				t.Fatal("unset URL accepted")
			}
		}()
		DatabaseURL()
	})
	t.Run("explicit", func(t *testing.T) {
		const dsn = "postgres://test:test@127.0.0.1:15432/disposable?sslmode=disable"
		t.Setenv("DATABASE_URL", dsn)
		if got := DatabaseURL(); got != dsn {
			t.Fatalf("URL changed: %q", got)
		}
	})
}
