package main

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGHGuardTevoReleaseBase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake gh")
	}
	root := t.TempDir()
	git := newProductRepo(t, filepath.Join(root, "repo"))
	git("remote", "add", "origin", "https://github.com/tevo-studio/widget.git")
	git("checkout", "-qb", "fix/rc-315-login")
	git("branch", "release/1.5.0")
	writeGHFixture(t, filepath.Join(root, "gh"), `#!/bin/sh
case "$1" in
  api) printf '%s\n' '[[{"name":"release/1.5.0"}]]' ;;
  pr)  printf '%s\n' 'mutation ran' ;;
esac
`)
	env := mapEnv(map[string]string{"PATH": root, "MULTICA_ISSUE_IDENTIFIER": "RC-315"})
	for _, base := range []string{"main", "release/1.5.0"} {
		t.Run(base, func(t *testing.T) {
			args := []string{"pr", "create", "--draft", "--title", "fix(login): restore login [squash]", "--body", "Restore login.", "--base", base}
			var out strings.Builder
			code, err := ghGuard(args, env, nil, &out, nil)
			if base == "main" {
				if err == nil || !strings.Contains(err.Error(), "release/1.5.0") || out.Len() != 0 {
					t.Fatalf("stdout=%q, err=%v; want refusal with the release branch", out.String(), err)
				}
			} else if err != nil || code != 0 || out.String() != "mutation ran\n" {
				t.Fatalf("exit=%d, stdout=%q, err=%v; want the mutation to run", code, out.String(), err)
			}
		})
	}
}

func TestTevoReleaseBaseExceptions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		command string
		pr      string
		stack   string
		pages   string
		want    string
	}{
		{name: "sync from actual default branch", command: "pr create --head trunk --base release/1.5.0 -R tevo-studio/widget"},
		{name: "untracked branch is not a sync", command: "pr create --head feature --base release/1.5.0 -R tevo-studio/widget", want: "default branch syncing"},
		{name: "release create stays human", command: "pr create --head release/1.5.0 --base trunk -R tevo-studio/widget", want: "a person must handle a release pull request"},
		{name: "release merge stays human", command: "pr merge https://github.com/tevo-studio/widget/pull/17", pr: `{"headRefName":"release/1.5.0","baseRefName":"trunk"}`, want: "a person must handle a release pull request"},
		{name: "stack create", command: "pr create --head rc-1-top --base rc-1-lower -R tevo-studio/widget", stack: `[{"headRefName":"rc-1-lower","baseRefName":"release/1.5.0"}]`},
		{name: "stack merge", command: "pr merge 17 -R tevo-studio/widget", pr: `{"headRefName":"rc-1-top","baseRefName":"rc-1-lower"}`, stack: `[{"headRefName":"rc-1-lower","baseRefName":"release/1.5.0"}]`},
		{name: "default used by a sync is still not a stack base", command: "pr create --head rc-1-top --base trunk -R tevo-studio/widget", stack: `[{"headRefName":"trunk","baseRefName":"release/1.5.0"}]`, want: tevoBaseHelp},
		{name: "fork lower layer does not count", command: "pr create --head rc-1-top --base rc-1-lower -R tevo-studio/widget", stack: `[{"headRefName":"rc-1-lower","baseRefName":"release/1.5.0","isCrossRepository":true}]`, want: tevoBaseHelp},
		{name: "retarget stack after lower merge", command: "pr edit 17 -B release/1.5.0 -R tevo-studio/widget"},
		{name: "reject retarget onto default", command: "pr edit 17 -B trunk -R tevo-studio/widget", pr: `{"headRefName":"rc-1-top","baseRefName":"release/1.5.0"}`, want: "release/1.4.0, release/1.5.0"},
		{name: "reject malformed version", command: "pr create --base release/1.5 -R tevo-studio/widget", want: tevoBaseHelp},
		{name: "refuse implicit create base", command: "pr create -R tevo-studio/widget", want: tevoBaseHelp},
		{name: "no release branches", command: "pr create --base trunk -R tevo-studio/widget", pages: `[[{"name":"trunk"}]]`, want: "has no release/X.Y.Z branch"},
		{name: "lookup error is distinct from an empty list", command: "pr create --base trunk -R tevo-studio/widget", pages: `null`, want: "Could not list release branches"},
		{name: "PR lookup failure rejects merge", command: "pr merge 17 -R tevo-studio/widget", want: "could not verify the pull request's branches"},
		{name: "ordinary edit does not read branches", command: "pr edit 17 --title Changelog -R tevo-studio/widget"},
		{name: "other owner", command: "pr create --base main -R other/widget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkGHRemoteRules(strings.Fields(tc.command), mapEnv(nil), func(args []string) ([]byte, error) {
				switch strings.Join(args[:2], " ") {
				case "repo view":
					return []byte(`{"nameWithOwner":"tevo-studio/widget","defaultBranchRef":{"name":"trunk"}}`), nil
				case "pr view":
					return []byte(tc.pr), nil
				case "pr list":
					return []byte(tc.stack), nil
				case "api --hostname":
					if tc.pages != "" {
						return []byte(tc.pages), nil
					}
					return []byte(`[[{"name":"release/1.5.0"}],[{"name":"release/1.4.0"}]]`), nil
				default:
					t.Fatalf("unexpected GitHub read %q", args)
					return nil, nil
				}
			})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err=%v, want %q", err, tc.want)
			}
		})
	}
}
