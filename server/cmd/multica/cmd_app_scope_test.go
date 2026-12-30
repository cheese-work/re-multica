package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
	for _, command := range []string{"git push publish HEAD", "git push", "bash -lc 'git push publish HEAD'"} {
		if out := runCIWaitHook(t, bashHookInput(command)); !strings.Contains(out, "xy001-prod-two is outside the approved app scope") {
			t.Fatalf("expected push refusal for %q, got %q", command, out)
		}
	}
	if out := runCIWaitHook(t, bashHookInput("git push origin HEAD")); out != "" {
		t.Fatalf("approved push refused: %s", out)
	}
	t.Setenv("MULTICA_ISSUE_ID", "11111111-1111-4111-8111-111111111111")
	if out := runCIWaitHook(t, bashHookInput("git push publish HEAD")); out != "" {
		t.Fatalf("issue exception refused: %s", out)
	}
}

func TestManagedGHAppScope(t *testing.T) {
	appScopeFixture(t)
	t.Setenv("MULTICA_GH_GUARD_DIR", t.TempDir())
	t.Setenv("GH_HOST", "github.com")
	t.Setenv("GH_REPO", "acme/xy001-prod-two")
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
		{"gh repo", strings.Fields("pr merge 17"), true},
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
		})
	}
	t.Setenv("MULTICA_ISSUE_ID", "11111111-1111-4111-8111-111111111111")
	if err := checkManagedGH(strings.Fields("pr merge 17 -R acme/xy001-prod-two"), os.Getenv); err != nil {
		t.Fatalf("issue exception refused: %v", err)
	}
	t.Setenv("MULTICA_APP_SCOPE_SOURCE", "repos/config-owner/policy/contents/404.json?ref=main")
	if err := checkManagedGH(strings.Fields("pr merge 17 -R acme/xy002-prod-one"), os.Getenv); err == nil ||
		!strings.Contains(err.Error(), "cannot read the approved repositories") {
		t.Fatalf("unavailable policy must refuse app merges: %v", err)
	}
	if err := checkManagedGH(strings.Fields("pr merge 17 -R acme/mobile-sdk"), os.Getenv); err != nil {
		t.Fatalf("SDK merge depends on app policy: %v", err)
	}
}

func appScopeFixture(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell")
	}
	t.Setenv("MULTICA_APP_SCOPE_ORG", "acme")
	t.Setenv("MULTICA_APP_SCOPE_SOURCE", "repos/config-owner/policy/contents/policy.json?ref=main")
	gh := filepath.Join(t.TempDir(), "gh")
	script := "#!/bin/sh\n" +
		"[ \"$2\" = 'repos/config-owner/policy/contents/policy.json?ref=main' ] || exit 1\n" +
		"printf '%s' '{\"version\":1,\"repository_allowlist\":{\"acme\":[\"xy002-prod-one\"]},\"app_scope_exceptions\":[{\"repository\":\"acme/xy001-prod-two\",\"issue_id\":\"11111111-1111-4111-8111-111111111111\"}]}'\n"
	if err := os.WriteFile(gh, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MULTICA_GH_PATH", gh)
	t.Setenv("MULTICA_ISSUE_ID", "22222222-2222-4222-8222-222222222222")
}
