package repoleak

import (
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	const titleCheck = "      - if: ${{ !contains(github.event.pull_request.title, '[squash]') }}\n"
	const bodyGrep = "    env:\n      TEXT: ${{ github.event.pull_request.body }}\n    steps:\n      - run: echo \"$TEXT\" | grep -E '\\[(squash|merge)\\]'\n"
	for _, tc := range []struct {
		name string
		file File
		ok   bool
	}{
		{"normal product CI", File{Path: ".github/workflows/ci.yml", Head: "on: [push, pull_request, merge_group]\n      - run: make test\n"}, true},
		{"matrix of merge methods", File{Path: ".github/workflows/ci.yml", InBase: true, Base: "name: CI\n", Head: "name: CI\n        mode: [merge, rebase]\n"}, true},
		{"single-method matrix next to a title-named target", File{Path: ".github/workflows/ci.yml", Head: "        mode: [merge]\n      - run: make test-title\n"}, true},
		{"agent title workflow by name", File{Path: ".github/workflows/pr-title-strategy.yml", Head: "on: pull_request\n"}, false},
		{"title marker check", File{Path: ".github/workflows/ci.yml", InBase: true, Base: "name: CI\n", Head: "name: CI\n" + titleCheck}, false},
		{"path with a space", File{Path: ".github/workflows/PR Hygiene.yml", Head: titleCheck}, false},
		{"non-ASCII path", File{Path: ".github/workflows/tiêu-đề.YAML", Head: titleCheck}, false},
		{"escaped marker regex", File{Path: ".github/workflows/hygiene.yaml", Head: "env:\n  PR_TITLE: x\n" + `        run: echo "$PR_TITLE" | grep -E '\[(squash|merge)\]'`}, false},
		{"jq marker regex", File{Path: ".github/workflows/h.yml", Head: `gh api "$URL" --jq '{title}' | jq -e '.title | test("\\[ *(?:squash|merge|rebase) *\\]")'`}, false},
		{"merge-admission boilerplate", File{Path: ".github/workflows/gate.yml", Head: "      - uses: ./.github/actions/merge-admission\n"}, false},
		{"composite action", File{Path: ".github/actions/pr/action.yml", Head: `    - run: test "$PR_TITLE" != "${PR_TITLE%[merge]}"`}, false},
		{"marker outside workflows", File{Path: "scripts/changelog.test.mjs", Head: `title: sectionFor("[squash] fix: A")`}, true},
		{"leaked workflow replaced by plain CI", File{Path: ".github/workflows/pr-title-strategy.yml", InBase: true, Base: "name: PR title strategy\n" + titleCheck, Head: "name: CI\n      - run: make test\n"}, true},
		{"unchanged leak kept while editing another line", File{Path: ".github/workflows/hygiene.yml", InBase: true, Base: titleCheck, Head: "    timeout-minutes: 5\n" + titleCheck}, true},
		{"second rule beside an unchanged one", File{Path: ".github/workflows/hygiene.yml", InBase: true, Base: titleCheck, Head: titleCheck + "      - uses: ./.github/actions/merge-admission\n"}, false},
		{"second title check beside an unchanged one", File{Path: ".github/workflows/hygiene.yml", InBase: true, Base: titleCheck, Head: titleCheck + "      - run: grep -q '[merge]' <<< \"$PR_TITLE\"\n"}, false},
		{"one of two rules removed", File{Path: ".github/workflows/hygiene.yml", InBase: true, Base: titleCheck + "      - uses: ./.github/actions/merge-admission\n", Head: titleCheck}, true},
		{"body check switched to the title", File{Path: ".github/workflows/hygiene.yml", InBase: true, Base: bodyGrep, Head: strings.Replace(bodyGrep, "pull_request.body", "pull_request.title", 1)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Check([]File{tc.file})
			if (err == nil) != tc.ok {
				t.Fatalf("Check error = %v, want ok=%v", err, tc.ok)
			}
			if err != nil && (strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), "Multica") || !strings.Contains(err.Error(), tc.file.Path)) {
				t.Fatalf("error %q is not a one-line pointer to Multica naming the file", err)
			}
		})
	}
}
