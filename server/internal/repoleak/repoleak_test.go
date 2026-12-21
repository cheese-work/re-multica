package repoleak

import (
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	const titleCheck = "      - if: ${{ !contains(github.event.pull_request.title, '[squash]') }}"
	for _, tc := range []struct {
		name   string
		change Change
		ok     bool
	}{
		{"normal product CI", Change{Path: ".github/workflows/ci.yml", New: true, Added: []string{"on: [push, pull_request, merge_group]", "      - run: make test"}}, true},
		{"matrix of merge methods", Change{Path: ".github/workflows/ci.yml", Added: []string{"        mode: [merge, rebase]"}, Content: "name: CI\njobs:\n  t:\n    strategy:\n      matrix:\n        mode: [merge, rebase]\n"}, true},
		{"agent title workflow by name", Change{Path: ".github/workflows/pr-title-strategy.yml", New: true}, false},
		{"title marker check", Change{Path: ".github/workflows/ci.yml", Added: []string{titleCheck}, Content: titleCheck}, false},
		{"path with a space", Change{Path: ".github/workflows/PR Hygiene.yml", New: true, Added: []string{titleCheck}, Content: titleCheck}, false},
		{"non-ASCII path", Change{Path: ".github/workflows/tiêu-đề.YAML", New: true, Added: []string{titleCheck}, Content: titleCheck}, false},
		{"escaped marker regex", Change{Path: ".github/workflows/hygiene.yaml", Added: []string{`        run: echo "$TITLE" | grep -E '\[(squash|merge)\]'`}, Content: "env:\n  TITLE: x\n"}, false},
		{"jq marker regex", Change{Path: ".github/workflows/h.yml", Added: []string{`test("\\[ *(?:squash|merge|rebase) *\\]")`}, Content: ".title"}, false},
		{"merge-admission boilerplate", Change{Path: ".github/workflows/gate.yml", Added: []string{"      - uses: ./.github/actions/merge-admission"}}, false},
		{"composite action", Change{Path: ".github/actions/pr/action.yml", Added: []string{`    - run: test "$PR_TITLE" != "${PR_TITLE%[merge]}"`}, Content: "PR_TITLE"}, false},
		{"marker outside workflows", Change{Path: "scripts/changelog.test.mjs", New: true, Added: []string{`sectionFor("[squash] fix: A")`}, Content: "title"}, true},
		{"leaked workflow replaced by plain CI", Change{Path: ".github/workflows/pr-title-strategy.yml", Added: []string{"      - run: make test"}, Content: "name: CI\n"}, true},
		{"unchanged leak kept while editing another line", Change{Path: ".github/workflows/pr-title-strategy.yml", Added: []string{"    timeout-minutes: 5"}, Content: titleCheck}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Check([]Change{tc.change})
			if (err == nil) != tc.ok {
				t.Fatalf("Check error = %v, want ok=%v", err, tc.ok)
			}
			if err != nil && (strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), "Multica") || !strings.Contains(err.Error(), tc.change.Path)) {
				t.Fatalf("error %q is not a one-line pointer to Multica naming the file", err)
			}
		})
	}
}
