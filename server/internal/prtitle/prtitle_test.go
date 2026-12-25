package prtitle

import (
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		title string
		ok    bool
	}{
		{"fix(cli): refuse unmarked titles (RC-1) [squash]", true},
		{"[merge] feat(daemon): add a guard (RC-2)", true},
		{"[squash] fix: x", true},
		{"fix(cli): refuse unmarked titles (RC-1)", false},
		{"", false},
		{"[squash] fix(cli): both (RC-1) [merge]", false},
		{"[squash] fix(cli): twice (RC-1) [squash]", false},
		{"fix(cli): wrong case (RC-1) [Squash]", false},
		{"fix(cli): [squash] in the middle (RC-1)", false},
		{"fix(cli): rebase is not offered (RC-1) [rebase]", false},
		{"fix(cli): padded marker (RC-1) [ squash ]", false},
		{"[squash]", false},
		{"[squash]fix(cli): no space", false},
		{" [squash] fix(cli): leading space", false},
		// Malformed brackets and control characters, as the removed checker refused.
		{"fix [squash_merge] [merge]", false},
		{"fix [ [merge]", false},
		{"[merge] x]", false},
		{"fix: merge] handling [squash]", false},
		{"[merge] x\nsecond line", false},
		{"fix(x): tab\there [squash]", false},
		{"   ", false},
		// Strategy words outside brackets and unrelated brackets stay valid.
		{"fix(merge): handle merge conflicts (RC-1) [squash]", true},
		{"feat: add [beta] merge view (RC-1) [squash]", true},
		{"[merge] fix(ui): rebase banner copy (RC-1)", true},
		// Conventional type(scope)!: subject, as commitlint's config-conventional reads it.
		{"feat(gh-guard)!: drop a flag (RC-1) [squash]", true},
		{"feat!: drop a flag (RC-1) [squash]", true},
		{"revert: feat(x): y (RC-1) [squash]", true},
		{"[merge] chore(sync): upstream v0.17.0 (RC-1)", true},
		{"build(deps, web): bump vite (RC-1) [squash]", true},
		// Real titles that reached CI or main without one: doop#205 and doop#89 went
		// red on commitlint, re-multica#5 and re-multica#17 landed as is.
		{"probe: pull_request_target policy check (CHE-9850), do not merge [squash]", false},
		{"spike(flutter-lane): S1b, Dart compiled and hot-reloaded in the viewer's browser with package:dartpad (CHE-7478) [squash]", false},
		{"[squash] design(rc84): lock approved Option A for S6, S5a and S7 (RC-95)", false},
		{"sync upstream v0.17.0 into re-multica main (RC-175) [merge]", false},
		{"[squash] x", false},
		{"Fix(cli): upper-case type (RC-1) [squash]", false},
		{"fix:no space (RC-1) [squash]", false},
		{"fix(): empty scope (RC-1) [squash]", false},
		{"fix(cli) : space before the colon (RC-1) [squash]", false},
		{"fix(cli):  two spaces (RC-1) [squash]", false},
		{"fix(cli): [squash]", false},
		{"[merge] fix(cli):", false},
		{"feature(cli): unknown type (RC-1) [squash]", false},
		{"(RC-1) fix(cli): key first [squash]", false},
		// Blank scope or subject by Unicode whitespace, and padding before the type.
		{"fix( ): blank scope (RC-1) [squash]", false},
		{"fix(\u3000): ideographic scope (RC-1) [squash]", false},
		{"[squash] fix: \u3000", false},
		{"fix: \u00a0no-break space first (RC-1) [squash]", false},
		{"fix: \u3000 [merge]", false},
		{"  fix: padded (RC-1) [merge]", false},
		{"\u3000fix: padded (RC-1) [merge]", false},
		{"[squash]  fix: two spaces after a leading marker (RC-1)", true},
		{"fix( cli ): padded scope (RC-1) [squash]", true},
		{"fix: x\u3000y (RC-1) [squash]", true},
	} {
		err := Check(tc.title)
		if (err == nil) != tc.ok {
			t.Errorf("Check(%q) error = %v, want ok=%v", tc.title, err, tc.ok)
		}
		if err != nil && (!strings.Contains(err.Error(), "[squash] or [merge]") || strings.Contains(err.Error(), "\n")) {
			t.Errorf("Check(%q) error %q is not a one-line fix hint", tc.title, err)
		}
	}
}

func TestCheckGH(t *testing.T) {
	const good, bad = "fix(x): y (RC-1) [squash]", "fix(x): y (RC-1)"
	for _, tc := range []struct {
		name string
		args []string
		ok   bool
	}{
		{"other commands pass", []string{"repo", "view", "--title", bad}, true},
		{"read-only pr commands pass", []string{"pr", "list", "--search", bad}, true},
		{"no arguments pass", nil, true},
		{"create with a valid title", []string{"pr", "create", "--draft", "--title", good, "--body-file", "pr.md"}, true},
		{"create alias new", []string{"pr", "new", "--title", good}, true},
		{"create with title=", []string{"pr", "create", "--title=" + good}, true},
		{"create with -t", []string{"pr", "create", "-t", good}, true},
		{"create with -tVALUE", []string{"pr", "create", "-t" + good}, true},
		{"create with clustered -dt", []string{"pr", "create", "-dt", good}, true},
		{"create missing marker", []string{"pr", "create", "--title", bad}, false},
		{"create dual marker", []string{"pr", "create", "-t", "[squash] fix(x): y [merge]"}, false},
		{"create without a title", []string{"pr", "create", "--fill"}, false},
		{"create with a dangling title flag", []string{"pr", "create", "--title"}, false},
		{"last title wins", []string{"pr", "create", "--title", good, "--title", bad}, false},
		{"flag values are not flags", []string{"pr", "create", "-b", "-t " + bad, "--repo", "o/r", "--title", good}, true},
		{"-- ends flags", []string{"pr", "create", "--title", good, "--", "--title", bad}, true},
		{"edit without a title", []string{"pr", "edit", "45", "--add-label", "ci"}, true},
		{"edit with a valid title", []string{"pr", "edit", "45", "--title", good}, true},
		{"edit with an unmarked title", []string{"pr", "edit", "45", "-R", "o/r", "--title", bad}, false},
		{"repo flag before pr", []string{"-R", "o/r", "pr", "create", "-t", bad}, false},
		{"repo flag between pr and create", []string{"pr", "--repo=o/r", "edit", "1", "--title", bad}, false},
		{"repo flag value named pr", []string{"--repo", "pr", "pr", "create", "--title", bad}, false},
		{"repo flag before pr, valid title", []string{"pr", "-R", "o/r", "create", "--title", good}, true},
		{"create help", []string{"pr", "create", "--help"}, true},
		{"create -h", []string{"pr", "create", "-h"}, true},
		// Help never waives a title that is set, so a misread help flag cannot skip the check.
		{"help turned off again", []string{"pr", "create", "--help", "--help=false", "-t", bad}, false},
		{"unknown flag value read as -h", []string{"pr", "edit", "1", "--attach", "-hero.png", "-t", bad}, false},
		{"help with an unmarked title", []string{"pr", "edit", "1", "--help", "-t", bad}, false},
		{"help turned off without a title", []string{"pr", "create", "--help", "--help=false"}, false},
		// Hard checks: gh 2.108 value flags are consumed, unknown flags and
		// ways to set a title outside --title are refused on create and edit.
		{"attachment value starting with -h", []string{"pr", "create", "--attach", "-hero.png", "--fill"}, false},
		{"attachment value then unmarked title", []string{"pr", "edit", "1", "--attach", "-hero.png", "-t", bad}, false},
		{"attachment with a valid title", []string{"pr", "create", "--attach", "./a.png#alt", "-t", good}, true},
		{"unknown long flag", []string{"pr", "create", "--frobnicate", "-t", good}, false},
		{"unknown shorthand", []string{"pr", "create", "-Z", "-t", good}, false},
		{"editor writes the title", []string{"pr", "create", "-e", "-t", good}, false},
		{"web form writes the title", []string{"pr", "create", "--web", "-t", good}, false},
		{"recover replays a saved title", []string{"pr", "create", "--recover", "f.json", "-t", good}, false},
		// gh reads help values with strconv.ParseBool: only true waives the title.
		{"help=0 then fill", []string{"pr", "create", "--help=0", "--fill"}, false},
		{"help=f then fill", []string{"pr", "create", "--help=f", "--fill"}, false},
		{"help=T without a title", []string{"pr", "create", "--help=T"}, true},
		{"recover file named false", []string{"pr", "create", "--recover", "false", "-t", good}, false},
		{"empty recover value", []string{"pr", "create", "--recover=", "-t", good}, false},
		{"editor=0 with a title", []string{"pr", "create", "--editor=0", "-t", good}, true},
		{"bool flag with a value", []string{"pr", "create", "--draft=false", "--dry-run", "-t", good}, true},
		{"other commands keep their own flags", []string{"repo", "view", "--json", "name"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := CheckGH(tc.args); (err == nil) != tc.ok {
				t.Fatalf("CheckGH(%q) error = %v, want ok=%v", tc.args, err, tc.ok)
			}
		})
	}
}
