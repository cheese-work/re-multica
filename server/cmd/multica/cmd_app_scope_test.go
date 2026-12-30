package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
)

func TestCIWaitHookAppScope(t *testing.T) {
	dir, git, _ := secretRepo(t)
	t.Chdir(dir)
	appScopeFixture(t)
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	git("config", "remote.origin.pushurl", "https://github.com/acme/xy002-prod-one.git")
	git("remote", "add", "publish", "https://github.com/acme/xy002-prod-one.git")
	git("config", "remote.publish.pushurl", "https://github.com/acme/xy002-prod-one.git")
	git("config", "--add", "remote.publish.pushurl", "git@github.com:acme/xy001-prod-two.git")
	git("config", "remote.pushDefault", "publish")
	for _, command := range []string{"git push publish HEAD", "git push --delete publish stale", "git push -d publish stale", "git push", "bash -lc 'git push publish HEAD'"} {
		if out := runCIWaitHook(t, bashHookInput(command)); !strings.Contains(out, "xy001-prod-two is outside the approved app scope") {
			t.Fatalf("expected push refusal for %q, got %q", command, out)
		}
	}
	for _, command := range []string{"git push origin HEAD", "git push --delete origin stale"} {
		if out := runCIWaitHook(t, bashHookInput(command)); out != "" {
			t.Fatalf("approved push %q refused: %s", command, out)
		}
	}
	t.Setenv("MULTICA_ISSUE_ID", "11111111-1111-4111-8111-111111111111")
	if out := runCIWaitHook(t, bashHookInput("git push publish HEAD")); out != "" {
		t.Fatalf("issue exception refused: %s", out)
	}
}

func TestManagedGHAppScope(t *testing.T) {
	policyUnavailable := appScopeFixture(t)
	t.Setenv("MULTICA_GH_GUARD_DIR", t.TempDir())
	t.Setenv("GH_HOST", "github.com")
	t.Setenv("GH_REPO", "acme/xy002-prod-one")
	for _, tc := range []struct {
		name string
		args []string
		deny bool
	}{
		{"prod-2", strings.Fields("pr merge 17 -R acme/xy001-prod-two --squash"), true},
		{"prod-1", strings.Fields("pr merge 17 -R Acme/XY002-Prod-One --squash"), false},
		{"same code", strings.Fields("pr merge 17 -R acme/xy002-other --squash"), true},
		{"template", strings.Fields("pr merge 17 -R acme/code-android-template"), false},
		{"sdk", strings.Fields("pr merge 17 -R acme/mobile-sdk"), false},
		{"other owner", strings.Fields("pr merge 17 -R other/xy001-prod-two"), false},
		{"gh repo", strings.Fields("pr merge 17"), false},
		{"merge short", strings.Fields("pr merge 5 -m -R acme/xy001-prod-two"), true},
		{"rebase short", strings.Fields("pr merge -r https://github.com/acme/xy001-prod-two/pull/17"), true},
		{"squash cluster", strings.Fields("pr merge 5 -sm -R acme/xy001-prod-two"), true},
		{"delete cluster", strings.Fields("pr merge -dm https://github.com/acme/xy001-prod-two/pull/17"), true},
		{"allowed merge short", strings.Fields("pr merge 17 -m -R acme/xy002-prod-one"), false},
		{"GraphQL merge", []string{"api", "graphql", "-f", "query=mutation { mergePullRequest(input:{pullRequestId:\"fixture-prod-two\"}) { clientMutationId } }"}, true},
		{"GraphQL approved", []string{"api", "graphql", "-f", "query=mutation($id:ID!) { mergePullRequest(input:{pullRequestId:$id}) { clientMutationId } }", "-f", "id=fixture-prod-one"}, false},
		{"GraphQL SDK", []string{"api", "graphql", "-f", "query=mutation { queue: enqueuePullRequest(input:{pullRequestId:\"fixture-sdk\"}) { clientMutationId } }"}, false},
		{"GraphQL ambiguous variable", []string{"api", "graphql", "-f", "query=mutation($id:ID!) { mergePullRequest(input:{pullRequestId:$id}) { clientMutationId } }", "-F", "id=fixture-prod-two", "-f", "id=fixture-prod-one"}, true},
		{"GraphQL unknown repo", []string{"api", "graphql", "-f", "query=mutation { mergePullRequest(input:{pullRequestId:\"fixture-unknown\"}) { clientMutationId } }"}, true},
		{"enterprise", strings.Fields("pr merge 17 -R github.example/acme/xy001-prod-two"), false},
		{"url", strings.Fields("pr merge https://github.com/acme/xy001-prod-two/pull/17"), true},
		{"REST", strings.Fields("api -X PUT repos/acme/xy001-prod-two/pulls/17/merge"), true},
		{"read", strings.Fields("api repos/acme/xy001-prod-two/pulls/17/merge"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkManagedGH(tc.args, os.Getenv)
			if tc.deny != (err != nil) {
				t.Fatalf("deny = %v, error = %v", tc.deny, err)
			}
			if tc.name == "GraphQL merge" && !strings.Contains(err.Error(), "xy001-prod-two is outside the approved app scope") {
				t.Fatalf("GraphQL merge did not evaluate the resolved repository: %v", err)
			}
		})
	}
	t.Setenv("MULTICA_ISSUE_ID", "11111111-1111-4111-8111-111111111111")
	if err := checkManagedGH(strings.Fields("pr merge 17 -R acme/xy001-prod-two"), os.Getenv); err != nil {
		t.Fatalf("issue exception refused: %v", err)
	}
	policyUnavailable.Store(true)
	if err := checkManagedGH(strings.Fields("pr merge 17 -R acme/xy002-prod-one"), os.Getenv); err == nil ||
		!strings.Contains(err.Error(), "cannot read the approved repositories") {
		t.Fatalf("unavailable policy must refuse app merges: %v", err)
	}
	if err := checkManagedGH(strings.Fields("pr merge 17 -R acme/mobile-sdk"), os.Getenv); err != nil {
		t.Fatalf("SDK merge depends on app policy: %v", err)
	}
}

func TestAppScopeSingleRepoProject(t *testing.T) {
	dir, git, _ := secretRepo(t)
	t.Chdir(dir)
	appScopeFixture(t)
	t.Setenv("MULTICA_GH_GUARD_DIR", t.TempDir())
	t.Setenv(cli.TaskConfigRootEnv, t.TempDir())
	// The run's gh can only access its own app repository. The policy
	// repository is outside that scope for every project in this replay.
	t.Setenv("MULTICA_GH_PATH", filepath.Join(dir, "missing-gh"))
	policy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repo/app-scope-policy" ||
			r.Header.Get("Authorization") != "Bearer single-repo-task" {
			http.Error(w, "unexpected policy request", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{"version":1,"repository_allowlist":{"acme":["xy002-prod-one"]}}`)
	}))
	defer policy.Close()
	t.Setenv("MULTICA_DAEMON_PORT", policy.URL[strings.LastIndex(policy.URL, ":")+1:])
	t.Setenv("MULTICA_TOKEN", "single-repo-task")

	for _, tc := range []struct{ repo, refusal string }{
		{"xy002-prod-one", ""},
		{"xy001-prod-two", "outside the approved app scope"},
		{"code-android-template", ""},
	} {
		t.Run(tc.repo, func(t *testing.T) {
			target := "acme/" + tc.repo
			git("config", "remote.origin.pushurl", "https://github.com/"+target+".git")
			expected := func(out string) bool {
				if tc.refusal == "" {
					return out == ""
				}
				return strings.Contains(out, tc.refusal)
			}
			if out := runCIWaitHook(t, bashHookInput("git push origin HEAD")); !expected(out) {
				t.Errorf("push: got %q, want refusal %q", out, tc.refusal)
			}
			for _, args := range [][]string{
				{"pr", "merge", "17", "-R", target, "--squash"},
				{"api", "-X", "PUT", "repos/" + target + "/pulls/17/merge"},
			} {
				err := checkManagedGH(args, os.Getenv)
				var out string
				if err != nil {
					out = err.Error()
				}
				if !expected(out) {
					t.Errorf("%v: got %v, want refusal %q", args, err, tc.refusal)
				}
			}
		})
	}
}

func appScopeFixture(t *testing.T) *atomic.Bool {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell")
	}
	t.Setenv("MULTICA_APP_SCOPE_ORG", "acme")
	var unavailable atomic.Bool
	policy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repo/app-scope-policy" || r.Header.Get("Authorization") != "Bearer app-scope-task" ||
			unavailable.Load() {
			http.Error(w, "unavailable", http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `{"version":1,"repository_allowlist":{"acme":["xy002-prod-one"]},"app_scope_exceptions":[{"repository":"acme/xy001-prod-two","issue_id":"11111111-1111-4111-8111-111111111111"}]}`)
	}))
	t.Cleanup(policy.Close)
	t.Setenv("MULTICA_DAEMON_PORT", strings.TrimPrefix(policy.URL, "http://127.0.0.1:"))
	t.Setenv("MULTICA_TOKEN", "app-scope-task")
	gh := filepath.Join(t.TempDir(), "gh")
	script := "#!/bin/sh\n" +
		"if [ \"$2\" = graphql ]; then\n" +
		"  case \"$8\" in\n" +
		"    id=fixture-prod-two) echo acme/xy001-prod-two;;\n" +
		"    id=fixture-prod-one) echo acme/xy002-prod-one;;\n" +
		"    id=fixture-sdk) echo acme/mobile-sdk;;\n" +
		"    *) exit 1;;\n" +
		"  esac\n  exit 0\nfi\nexit 1\n"
	if err := os.WriteFile(gh, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MULTICA_GH_PATH", gh)
	t.Setenv("MULTICA_ISSUE_ID", "22222222-2222-4222-8222-222222222222")
	return &unavailable
}
