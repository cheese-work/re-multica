package ciguard

import "testing"

func TestCheckWholeSuite(t *testing.T) {
	for _, tc := range []struct {
		command string
		deny    bool
	}{
		{"go test ./...", true},
		{"timeout 600 go test ./...", true},
		{"timeout 10m bun run test", true},
		{"go test -c ./internal/handler", false},
		{"go test -list . ./...", false},
		{"go test --run X ./...", false},
		{"go test -race ./...", true},
		{"go test ./internal/handler", true},
		{"bun run test", true},
		{"bunx vitest run", true},
		{"vitest run", true},
		{"npm test", true},
		{"pnpm test -- --coverage", true},
		{"pnpm --filter @multica/core test", true},
		{"pnpm exec vitest run --reporter verbose", true},
		{"go test ./internal/handler -run TestX", false},
		{"go test ./... -run=TestX", false},
		{"go test ./internal/ciguard", false},
		{"bunx vitest run tests/a.test.ts", false},
		{"pnpm --filter @multica/core test a.test.ts", false},
		{"npm test -- -t 'one test'", false},
		{"vitest run --testNamePattern=one", false},
		{"bun test", false},
		{"echo 'bunx vitest run'", false},
		{"git commit -m 'go test ./...; bun run test'", false},
		{"# go test ./...", false},
		{"cat <<'EOF'\ngo test ./...\nbun run test\nEOF", false},
		{"cat <<'EOF'\nbun run test\nEOF\ngo test ./...", true},
		{"bun run test 'unterminated", false},
		{"MULTICA_ALLOW_WHOLE_SUITE=1 go test ./...", false},
		{"env MULTICA_ALLOW_WHOLE_SUITE=1 bunx vitest run", false},
		{"MULTICA_ALLOW_WHOLE_SUITE=0 go test ./...", true},
		{"echo MULTICA_ALLOW_WHOLE_SUITE=1; bun run test", true},
		{"MULTICA_ALLOW_WHOLE_SUITE=1 echo ok; npm test", true},
		{"go test ./internal/ciguard && npm test", true},
	} {
		t.Run(tc.command, func(t *testing.T) {
			got := CheckWholeSuite(tc.command)
			if (got != "") != tc.deny {
				t.Fatalf("CheckWholeSuite(%q) = %q; deny = %v", tc.command, got, tc.deny)
			}
		})
	}
}
