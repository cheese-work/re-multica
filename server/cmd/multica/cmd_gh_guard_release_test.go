package main

import (
	"path/filepath"
	"runtime"
	"slices"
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
  api)
    case "$*" in
      */tags?*) printf '%s\n' '[[]]' ;;
      */branches?*) printf '%s\n' '[[{"name":"release/1.5.0"}]]' ;;
      *) printf '%s\n' '{"files":[]}' ;;
    esac ;;
  repo) printf '%s\n' '{"nameWithOwner":"tevo-studio/widget","defaultBranchRef":{"name":"main"}}' ;;
  pr)
    if [ "$2" = list ]; then printf '%s\n' '[]'; else printf '%s\n' 'mutation ran'; fi ;;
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
		name           string
		command        string
		pr             string
		stack          string
		pages          string
		comparison     string
		wantComparison string
		want           string
	}{
		{name: "CI create on default", command: "pr create --head rc-1-ci --base trunk -R tevo-studio/code-android-template-fork", wantComparison: "trunk...rc-1-ci"},
		{name: "CI retarget checks prospective base", command: "pr edit 17 -B trunk -R tevo-studio/widget", pr: `{"headRefName":"rc-1-ci","headRefOid":"0123456789abcdef0123456789abcdef01234567","baseRefName":"release/1.5.0"}`, wantComparison: "trunk...0123456789abcdef0123456789abcdef01234567"},
		{name: "CI merge checks GitHub head", command: "pr merge 17 -R tevo-studio/widget", pr: `{"headRefName":"rc-1-ci","headRefOid":"0123456789abcdef0123456789abcdef01234567","baseRefName":"trunk"}`, wantComparison: "trunk...0123456789abcdef0123456789abcdef01234567"},
		{name: "mixed PR", command: "pr create --head rc-1-ci --base trunk -R tevo-studio/widget", wantComparison: "trunk...rc-1-ci", comparison: `{"files":[{"filename":".github/workflows/ci.yml"},{"filename":"app/src/App.kt"}]}`, want: tevoBaseHelp},
		{name: "Gradle in companion directory", command: "pr create --head rc-1-ci --base trunk -R tevo-studio/widget", wantComparison: "trunk...rc-1-ci", comparison: `{"files":[{"filename":".github/workflows/ci.yml"},{"filename":"tools/build.gradle.kts"}]}`, want: tevoBaseHelp},
		{name: "rename from product", command: "pr create --head rc-1-ci --base trunk -R tevo-studio/widget", wantComparison: "trunk...rc-1-ci", comparison: `{"files":[{"filename":".github/workflows/ci.yml","previous_filename":"src/run.sh","status":"renamed"}]}`, want: tevoBaseHelp},
		{name: "companions alone are not CI", command: "pr create --head rc-1-ci --base trunk -R tevo-studio/widget", wantComparison: "trunk...rc-1-ci", comparison: `{"files":[{"filename":"scripts/check.sh"}]}`, want: tevoBaseHelp},
		{name: "comparison unavailable", command: "pr create --head rc-1-ci --base trunk -R tevo-studio/widget", wantComparison: "trunk...rc-1-ci", comparison: `{}`, want: tevoBaseHelp},
		{name: "sync from actual default branch", command: "pr create --head trunk --base release/1.5.0 -R tevo-studio/widget"},
		{name: "untracked branch is not a sync", command: "pr create --head feature --base release/1.5.0 -R tevo-studio/widget", want: "default branch syncing"},
		{name: "release create stays human", command: "pr create --head release/1.5.0 --base trunk -R tevo-studio/widget", want: "a person must handle a release pull request"},
		{name: "release merge stays human", command: "pr merge https://github.com/tevo-studio/widget/pull/17", pr: `{"headRefName":"release/1.5.0","baseRefName":"trunk"}`, want: "a person must handle a release pull request"},
		{name: "stack create", command: "pr create --head rc-1-top --base rc-1-lower -R tevo-studio/widget", stack: `[{"headRefName":"rc-1-lower","baseRefName":"release/1.5.0"}]`},
		{name: "stack merge", command: "pr merge 17 -R tevo-studio/widget", pr: `{"headRefName":"rc-1-top","baseRefName":"rc-1-lower"}`, stack: `[{"headRefName":"rc-1-lower","baseRefName":"release/1.5.0"}]`},
		{name: "default used by a sync is still not a stack base", command: "pr create --head rc-1-top --base trunk -R tevo-studio/widget", stack: `[{"headRefName":"trunk","baseRefName":"release/1.5.0"}]`, wantComparison: "trunk...rc-1-top", comparison: `{"files":[{"filename":"app/src/App.kt"}]}`, want: tevoBaseHelp},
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
			var gotComparison string
			err := checkGHRemoteRules(strings.Fields(tc.command), mapEnv(nil), func(args []string) ([]byte, error) {
				switch strings.Join(args[:2], " ") {
				case "repo view":
					if args[2] == "tevo-studio/code-android-template-fork" {
						return []byte(`{"nameWithOwner":"tevo-studio/code-android-template-fork","defaultBranchRef":{"name":"trunk"}}`), nil
					}
					return []byte(`{"nameWithOwner":"tevo-studio/widget","defaultBranchRef":{"name":"trunk"}}`), nil
				case "pr view":
					return []byte(tc.pr), nil
				case "pr list":
					if slices.Contains(args, "merged") {
						return []byte(`[]`), nil
					}
					return []byte(tc.stack), nil
				case "api --hostname":
					if _, ref, ok := strings.Cut(args[3], "/compare/"); ok {
						gotComparison, _, _ = strings.Cut(ref, "?")
						if tc.comparison != "" {
							return []byte(tc.comparison), nil
						}
						return []byte(`{"files":[{"filename":".github/workflows/ci.yml"},{"filename":"tools/check.sh"}]}`), nil
					}
					if strings.Contains(args[len(args)-1], "/tags?") {
						return []byte(`[[]]`), nil
					}
					if tc.pages != "" {
						return []byte(tc.pages), nil
					}
					return []byte(`[[{"name":"release/1.5.0"}],[{"name":"release/1.4.0"}]]`), nil
				default:
					t.Fatalf("unexpected GitHub read %q", args)
					return nil, nil
				}
			})
			if gotComparison != tc.wantComparison {
				t.Errorf("compared %q, want %q", gotComparison, tc.wantComparison)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err=%v, want %q", err, tc.want)
			}
		})
	}
}

func TestTevoReleaseStackTraversal(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lastLayer string
		allowed   bool
	}{
		{name: "deep stack", lastLayer: `{"headRefName":"bottom","baseRefName":"release/1.5.0"}`, allowed: true},
		{name: "loop", lastLayer: `{"headRefName":"bottom","baseRefName":"lower"}`},
		{name: "fork", lastLayer: `{"headRefName":"bottom","baseRefName":"release/1.5.0","isCrossRepository":true}`},
		{name: "missing open layer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookups := map[string]bool{}
			args := strings.Fields("pr create --head rc-1-top --base lower -R tevo-studio/widget")
			err := checkGHRemoteRules(args, mapEnv(nil), func(args []string) ([]byte, error) {
				switch strings.Join(args[:2], " ") {
				case "repo view":
					return []byte(`{"nameWithOwner":"tevo-studio/widget","defaultBranchRef":{"name":"trunk"}}`), nil
				case "pr list":
					if !slices.Contains(args, "--head") || !slices.Contains(args, "open") {
						t.Fatalf("expected an open PR lookup by head, got %q", args)
					}
					head := args[slices.Index(args, "--head")+1]
					if lookups[head] {
						t.Fatalf("repeated lookup for %s", head)
					}
					lookups[head] = true
					layer := map[string]string{
						"lower":  `{"headRefName":"lower","baseRefName":"middle"}`,
						"middle": `{"headRefName":"middle","baseRefName":"bottom"}`,
						"bottom": tc.lastLayer,
					}[head]
					return []byte("[" + layer + "]"), nil
				case "api --hostname":
					return []byte(`[[]]`), nil
				default:
					t.Fatalf("unexpected GitHub read %q", args)
					return nil, nil
				}
			})
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed=%t, err=%v; want allowed=%t", err == nil, err, tc.allowed)
			}
			if !lookups["bottom"] {
				t.Fatal("expected the guard to reach the bottom layer")
			}
		})
	}
}

func TestTevoReleaseRefusalOmitsShippedBranches(t *testing.T) {
	args := strings.Fields("pr create --head rc-1-top -R tevo-studio/widget")
	err := checkGHRemoteRules(args, mapEnv(nil), func(args []string) ([]byte, error) {
		switch strings.Join(args[:2], " ") {
		case "api --hostname":
			if strings.Contains(args[len(args)-1], "/tags?") {
				return []byte(`[[],[{"name":"1.2.0"},{"name":"v1.3.0"}]]`), nil
			}
			return []byte(`[[{"name":"release/1.2.0"},{"name":"release/1.3.0"}],[{"name":"release/1.4.0"},{"name":"release/1.5.0"}]]`), nil
		case "repo view":
			return []byte(`{"nameWithOwner":"tevo-studio/widget","defaultBranchRef":{"name":"trunk"}}`), nil
		case "pr list":
			if !slices.Contains(args, "merged") || !slices.Contains(args, "trunk") {
				t.Fatalf("expected PRs merged into the default branch, got %q", args)
			}
			if slices.Contains(args, "release/1.4.0") {
				return []byte(`[{"headRefName":"release/1.4.0","isCrossRepository":false}]`), nil
			}
			return []byte(`[]`), nil
		default:
			t.Fatalf("unexpected GitHub read %q", args)
			return nil, nil
		}
	})
	if err == nil {
		t.Fatal("expected a release base refusal")
	}
	_, releases, _ := strings.Cut(err.Error(), "Available release branches: ")
	if releases != "release/1.5.0" {
		t.Fatalf("got %q; want only release/1.5.0", err)
	}
}
