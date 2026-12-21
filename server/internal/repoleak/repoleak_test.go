package repoleak

import (
	"strings"
	"testing"
)

func added(path string, lines ...string) string {
	var b strings.Builder
	b.WriteString("diff --git a/" + path + " b/" + path + "\nnew file mode 100644\n--- /dev/null\n+++ b/" + path + "\n@@ -0,0 +1,9 @@\n")
	for _, l := range lines {
		b.WriteString("+" + l + "\n")
	}
	return b.String()
}

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		name, diff string
		ok         bool
	}{
		{"no changes", "", true},
		{"normal product CI", added(".github/workflows/ci.yml", "name: CI", "on: [push, pull_request, merge_group]", "jobs:", "  test:", "    runs-on: ubuntu-latest", "    steps:", "      - run: make test"), true},
		{"agent title workflow by name", added(".github/workflows/pr-title-strategy.yml", "name: PR title", "on: pull_request"), false},
		{"title marker check in product CI", added(".github/workflows/ci.yml", "      - if: ${{ !contains(github.event.pull_request.title, '[squash]') }}", "        run: exit 1"), false},
		{"escaped marker regex", added(".github/workflows/hygiene.yaml", `        run: echo "$TITLE" | grep -E '\[(squash|merge)\]'`), false},
		{"merge-admission boilerplate", added(".github/workflows/gate.yml", "      - uses: ./.github/actions/merge-admission"), false},
		{"composite action", added(".github/actions/pr/action.yml", "    - run: test \"$T\" != \"${T%[merge]}\""), false},
		{"marker outside workflows", added("scripts/changelog.test.mjs", `assert.equal(sectionFor("[squash] fix: A"), "Bug Fixes")`), true},
		{"removing a leaked rule", "diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml\n--- a/.github/workflows/ci.yml\n+++ b/.github/workflows/ci.yml\n@@ -4 +3,0 @@\n-      - if: contains(github.event.pull_request.title, '[squash]')\n", true},
		{"deleting the workflow", "diff --git a/.github/workflows/pr-title-strategy.yml b/.github/workflows/pr-title-strategy.yml\ndeleted file mode 100644\n--- a/.github/workflows/pr-title-strategy.yml\n+++ /dev/null\n@@ -1,2 +0,0 @@\n-name: PR title\n-on: pull_request\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Check(tc.diff)
			if (err == nil) != tc.ok {
				t.Fatalf("Check error = %v, want ok=%v", err, tc.ok)
			}
			if err != nil && (strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), "Multica")) {
				t.Fatalf("error %q is not a one-line pointer to Multica", err)
			}
		})
	}
}
