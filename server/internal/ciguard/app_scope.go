package ciguard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/upstreampr"
)

const AppScopeOrgEnv = "MULTICA_APP_SCOPE_ORG"

const AppScopePolicyLimit = 64 << 10

var (
	appRepoName = regexp.MustCompile("^([a-z]{2,3}[0-9]{3})")
	scopeSlug   = regexp.MustCompile("^[a-z0-9][a-z0-9_.-]*$")
	scopeIssue  = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
)

type AppScope struct {
	org, issue, daemonPort, taskToken string
}

func TaskAppScope(getenv func(string) string) AppScope {
	return AppScope{
		org:        strings.ToLower(strings.TrimSpace(getenv(AppScopeOrgEnv))),
		issue:      strings.ToLower(getenv("MULTICA_ISSUE_ID")),
		daemonPort: strings.TrimSpace(getenv("MULTICA_DAEMON_PORT")),
		taskToken:  strings.TrimSpace(getenv("MULTICA_TOKEN")),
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
	raw, err := s.readPolicy(ctx)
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

func (s AppScope) readPolicy(ctx context.Context) ([]byte, error) {
	port, err := strconv.ParseUint(s.daemonPort, 10, 16)
	if err != nil || port == 0 || s.taskToken == "" {
		return nil, errors.New("missing app scope policy connection")
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/repo/app-scope-policy", port), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.taskToken)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("app scope policy status %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, AppScopePolicyLimit+1))
	if len(raw) > AppScopePolicyLimit {
		return nil, errors.New("app scope policy exceeds size limit")
	}
	return raw, err
}
