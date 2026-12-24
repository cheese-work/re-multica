package upstreampr

import (
	"strings"
	"testing"
)

func TestName(t *testing.T) {
	for in, want := range map[string]string{
		"acme/app":                           "acme/app",
		"github.com/Acme/App":                "acme/app",
		"https://github.com/acme/app.git":    "acme/app",
		"https://github.com/acme/app/":       "acme/app",
		"ssh://git@github.com/acme/app.git":  "acme/app",
		"git@github.com:acme/app.git":        "acme/app",
		"app":                                "",
		"":                                   "",
		"https://github.com/acme/app/pull/1": "",
	} {
		if got := Name(in); got != want {
			t.Errorf("Name(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTarget(t *testing.T) {
	env := func(k string) string { return map[string]string{}[k] }
	current := func() string { return "git@github.com:acme/app.git" }
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"pr", "create", "-R", "acme/app"}, "acme/app"},
		{[]string{"pr", "--repo=o/r", "new", "-t", "x"}, "o/r"},
		{[]string{"-R", "o/r", "pr", "create"}, "o/r"},
		{[]string{"pr", "create", "-t", "x"}, "git@github.com:acme/app.git"},
		{[]string{"pr", "view", "1", "-R", "acme/app"}, ""},
		{[]string{"pr", "edit", "1", "-R", "acme/app", "-t", "x"}, ""},
		{[]string{"api", "-X", "POST", "repos/acme/app/pulls"}, "acme/app"},
		{[]string{"api", "-XPOST", "/repos/acme/app/pulls/"}, "acme/app"},
		{[]string{"api", "--method", "post", "https://api.github.com/repos/acme/app/pulls"}, "api.github.com/acme/app"},
		{[]string{"api", "--hostname", "ghe.example.com", "-X", "POST", "repos/acme/app/pulls"}, "ghe.example.com/acme/app"},
		{[]string{"api", "repos/acme/app/pulls", "-f", "head=x"}, "acme/app"},
		{[]string{"api", "repos/acme/app/pulls", "--input", "pr.json"}, "acme/app"},
		{[]string{"api", "-H", "Accept: x", "--field=title=x", "repos/{owner}/{repo}/pulls"}, "acme/app"},
		{[]string{"api", "-iX", "POST", "repos/acme/app/pulls"}, "acme/app"},
		{[]string{"api", "-iXPOST", "repos/acme/app/pulls"}, "acme/app"},
		{[]string{"api", "-iX=POST", "repos/acme/app/pulls"}, "acme/app"},
		{[]string{"api", "-if", "head=x", "repos/acme/app/pulls"}, "acme/app"},
		{[]string{"api", "-i=true", "-X", "POST", "repos/acme/app/pulls"}, "acme/app"},
		{[]string{"api", "repos/:owner/:repo/pulls", "-f", "head=x"}, "acme/app"},
		{[]string{"api", "repos/acme/app/pulls"}, ""},
		{[]string{"api", "-X", "GET", "repos/acme/app/pulls", "-f", "state=open"}, ""},
		{[]string{"api", "-X", "POST", "repos/acme/app/pulls/1/reviews"}, ""},
		{[]string{"api", "-X", "POST", "repos/acme/app/issues"}, ""},
		{[]string{"api", "--paginate", "-q", ".[]", "repos/acme/app/pulls"}, ""},
		{[]string{"repo", "view"}, ""},
	} {
		if got := Target(tc.args, env, current); got != tc.want {
			t.Errorf("Target(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
	ghRepo := func(k string) string { return map[string]string{"GH_REPO": "o/r"}[k] }
	if got := Target([]string{"pr", "create"}, ghRepo, current); got != "o/r" {
		t.Errorf("GH_REPO: Target = %q, want o/r", got)
	}
}

func TestBaseRemote(t *testing.T) {
	for _, tc := range []struct{ config, want string }{
		{"remote.origin.url https://github.com/acme/app-fork\n", "https://github.com/acme/app-fork"},
		{"remote.origin.url F\nremote.upstream.url U\n", "U"},
		{"remote.origin.url F\nremote.github.url G\n", "G"},
		{"remote.mine.url M\nremote.other.url O\n", "M"},
		{"remote.origin.url F\nremote.upstream.url U\nremote.origin.gh-resolved base\n", "F"},
		{"remote.upstream.url U\nremote.upstream.gh-resolved acme/app-fork\n", "acme/app-fork"},
		{"", ""},
	} {
		if got := BaseRemote(tc.config); got != tc.want {
			t.Errorf("BaseRemote(%q) = %q, want %q", tc.config, got, tc.want)
		}
	}
}

func TestCheck(t *testing.T) {
	repos := []string{"https://github.com/acme/app-fork", "https://github.com/acme/tool", "", "other/lib-fork"}
	err := Check("github.com/Acme/App", repos, "")
	want := "refused: agent PRs go to acme/app-fork (base main); acme/app is updated only by the fork promotion workflow."
	if err == nil || err.Error() != want || strings.Contains(err.Error(), "\n") {
		t.Fatalf("upstream with a fork: err=%v, want %q", err, want)
	}
	for _, target := range []string{"acme/app-fork", "acme/tool", "acme/lib", "", "not a repo"} {
		if err := Check(target, repos, ""); err != nil {
			t.Errorf("Check(%q) = %v, want nil", target, err)
		}
	}
	// The fork is on github.com: the same owner/name elsewhere is unrelated.
	for _, tc := range []struct {
		target, ghHost string
		refuse         bool
	}{
		{"acme/app", "", true},
		{"api.github.com/acme/app", "", true},
		{"git@github.com:acme/app.git", "", true},
		{"git@github-work:acme/app.git", "", true},
		{"ssh://git@ssh.github.com:443/acme/app.git", "", true},
		{"github.example.com/acme/app", "", false},
		{"https://github.example.com/acme/app.git", "", false},
		{"acme/app", "github.example.com", false},
		{"github.com/acme/app", "github.example.com", true},
	} {
		if err := Check(tc.target, repos, tc.ghHost); (err != nil) != tc.refuse {
			t.Errorf("Check(%q, GH_HOST=%q) = %v, want refused=%v", tc.target, tc.ghHost, err, tc.refuse)
		}
	}
	if err := Check("acme/app", nil, ""); err != nil {
		t.Errorf("no task repos: %v", err)
	}
}
