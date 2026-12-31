package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrateCLIPortGuard(t *testing.T) {
	for _, tt := range []struct {
		name      string
		direction string
		dbURL     string
		setEmpty  bool
		wantGuard bool
	}{
		{name: "down unset", direction: "down", wantGuard: true},
		{name: "down empty", direction: "down", setEmpty: true, wantGuard: true},
		{name: "down missing port", direction: "down", dbURL: "postgres://user:1234@localhost/db", wantGuard: true},
		{name: "down empty port", direction: "down", dbURL: "postgres://localhost:/db", wantGuard: true},
		{name: "down empty override", direction: "down", dbURL: "postgres://localhost:55432/db?port=", wantGuard: true},
		{name: "down empty final override", direction: "down", dbURL: "postgres://localhost:55432/db?port=55432&port=", wantGuard: true},
		{name: "down empty query fallback port", direction: "down", dbURL: "postgres://localhost,other/db?port=55432%2C", wantGuard: true},
		{name: "down keyword DSN without port", direction: "down", dbURL: "host=localhost dbname=db", wantGuard: true},
		{name: "down mixed fallback ports", direction: "down", dbURL: "postgres://localhost,other:55432/db", wantGuard: true},
		{name: "down explicit", direction: "down", dbURL: "postgres://localhost:5432/db"},
		{name: "down explicit IPv6", direction: "down", dbURL: "postgresql://user:pass@[::1]:55432/db"},
		{name: "down explicit query port", direction: "down", dbURL: "postgres://localhost/db?port=55432"},
		{name: "down explicit fallback ports", direction: "down", dbURL: "postgres://localhost:55432,other:55433/db"},
		{name: "up unset", direction: "up"},
		{name: "up missing port", direction: "up", dbURL: "postgres://localhost/db"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMigrateCLIProcess$", "--", tt.direction)
			// pgx must load this nonexistent service file before it can dial.
			// The base implementation and valid controls therefore fail safely.
			cmd.Env = []string{
				"PGSERVICE=migration-test",
				"PGSERVICEFILE=" + filepath.Join(t.TempDir(), "missing.conf"),
				"PGPORT=55432",
			}
			if tt.dbURL != "" || tt.setEmpty {
				cmd.Env = append(cmd.Env, "DATABASE_URL="+tt.dbURL)
			}
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
				t.Fatalf("want exit code 1, got %v: %s", err, out)
			}
			want := "failed to read service"
			if tt.wantGuard {
				want = "migrate down requires DATABASE_URL with an explicit PostgreSQL port"
			}
			if !strings.Contains(string(out), want) {
				t.Fatalf("want %q, got %s", want, out)
			}
		})
	}
}

func TestMigrateCLIProcess(t *testing.T) {
	if len(os.Args) != 4 || os.Args[2] != "--" {
		return
	}
	os.Args = []string{"migrate", os.Args[3]}
	main()
}
