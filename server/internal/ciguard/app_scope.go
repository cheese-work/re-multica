package ciguard

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/upstreampr"
)

const (
	AppScopeOrgEnv    = "MULTICA_APP_SCOPE_ORG"
	AppScopeSourceEnv = "MULTICA_APP_SCOPE_SOURCE"
)

var (
	appRepoName = regexp.MustCompile("^([a-z]{2,3}[0-9]{3})")
	scopeSlug   = regexp.MustCompile("^[a-z0-9][a-z0-9_.-]*$")
	scopeSource = regexp.MustCompile("^repos/[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+/contents/[a-zA-Z0-9_./-]+[?]ref=[a-zA-Z0-9_./-]+$")
	scopeIssue  = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
)

type AppScope struct {
	org, source, gh, issue string
	env                    []string
}

func TaskAppScope(getenv func(string) string, commandEnv []string) AppScope {
	gh := getenv("MULTICA_GH_PATH")
	if gh == "" {
		gh = "gh"
	}
	return AppScope{
		org:    strings.ToLower(strings.TrimSpace(getenv(AppScopeOrgEnv))),
		source: strings.TrimSpace(getenv(AppScopeSourceEnv)),
		issue:  strings.ToLower(getenv("MULTICA_ISSUE_ID")),
		gh:     gh,
		env:    commandEnv,
	}
}

func (s AppScope) Enabled() bool { return s.org != "" }

// Check restricts coded app repositories by exact repository name. This also
// distinguishes two repositories whose names start with the same app code.
func (s AppScope) Check(ctx context.Context, targets ...string) string {
	var apps []string
	for _, target := range targets {
		host, name := upstreampr.Split(target)
		owner, repo, _ := strings.Cut(name, "/")
		if owner == s.org && (host == "" || host == "github.com") && appRepoName.MatchString(repo) {
			apps = append(apps, name)
		}
	}
	if len(apps) == 0 {
		return ""
	}
	unavailable := fmt.Sprintf("app scope: cannot read the approved repositories for %s; retry when the canonical policy is available", s.org)
	if !scopeSource.MatchString(s.source) {
		return unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.gh, "api", s.source, "--hostname", "github.com", "-H", "Accept: application/vnd.github.raw+json")
	cmd.Env = s.env
	cmd.WaitDelay = 100 * time.Millisecond
	raw, err := cmd.Output()
	var policy struct {
		Version             int
		RepositoryAllowlist map[string][]string `json:"repository_allowlist"`
		Exceptions          []struct {
			Repository string
			IssueID    string `json:"issue_id"`
		} `json:"app_scope_exceptions"`
	}
	if err != nil || json.Unmarshal(raw, &policy) != nil || policy.Version != 1 {
		return unavailable
	}
	repos := policy.RepositoryAllowlist[s.org]
	if len(repos) == 0 {
		return unavailable
	}
	approved := make(map[string]bool, len(repos))
	for _, repo := range repos {
		repo = strings.ToLower(repo)
		name := s.org + "/" + repo
		if !scopeSlug.MatchString(repo) || approved[name] {
			return unavailable
		}
		approved[name] = true
	}
	for _, entry := range policy.Exceptions {
		name := strings.ToLower(entry.Repository)
		owner, repo, _ := strings.Cut(name, "/")
		if !scopeSlug.MatchString(owner) || !scopeSlug.MatchString(repo) || !scopeIssue.MatchString(entry.IssueID) {
			return unavailable
		}
		if entry.IssueID == s.issue {
			approved[name] = true
		}
	}
	for _, name := range apps {
		if !approved[name] {
			return fmt.Sprintf("app scope: %s is outside the approved app scope; ask the policy owner to record a newer order for this repository and issue", name)
		}
	}
	return ""
}
