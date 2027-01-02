package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

var repoGHProxyCmd = &cobra.Command{
	Use:                "gh-proxy",
	Short:              "Internal proxy for task gh CLI authentication and PR sync",
	Hidden:             true,
	DisableFlagParsing: true,
	RunE:               runRepoGHProxy,
}

type ghProxyAuthRequest struct {
	Draft           *protocol.DraftReservationRequest `json:"draft,omitempty"`
	ReviewThreadIDs []string                          `json:"review_thread_ids,omitempty"`
	RepoURL         string                            `json:"repo_url,omitempty"`
	OperationKind   string                            `json:"operation_kind,omitempty"`
	ReadBucket      string                            `json:"read_bucket,omitempty"`
}

type ghProxyAuthResponse struct {
	Draft    *protocol.DraftReservationResult `json:"draft,omitempty"`
	Mode     string                           `json:"mode"`
	Token    string                           `json:"token,omitempty"`
	Reason   string                           `json:"reason,omitempty"`
	deferred bool
}

type ghInvocationInfo struct {
	RepoURL          string
	ReviewThreadIDs  []string
	QueryRepoURL     string // the one repository a `gh api graphql` query names
	ReadBucket       string
	OperationKind    string // "repo" | "host_only"
	PRMutating       bool
	PRSubcommand     string
	TargetPRNumber   int
	TargetPRSelector string // PR number ("73") or explicit branch name ("feature/update")
}

var ghPRURLPattern = regexp.MustCompile(`https?://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull/(\d+)`)

func runRepoGHProxy(_ *cobra.Command, args []string) error {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	args, cleanup, intentErr := defaultPartialIntent(args, os.Getenv, os.Stderr)
	if intentErr != nil {
		return intentErr
	}
	defer cleanup()
	// Agents reach this through MULTICA_GH_PATH without the PATH gh guard, so
	// the agent PR rules run here, before any auth request.
	if strings.TrimSpace(os.Getenv("MULTICA_GH_GUARD_DIR")) != "" {
		if err := checkGHRules(args, os.Getenv); err != nil {
			return err
		}
	}
	realGH := resolveRealGHExecutable()
	if realGH == "" {
		return fmt.Errorf("gh executable not found in PATH")
	}

	cwd, _ := os.Getwd()
	info := classifyGHInvocation(args, os.Getenv("GH_REPO"), cwd)

	daemonPort := strings.TrimSpace(os.Getenv("MULTICA_DAEMON_PORT"))
	taskToken := strings.TrimSpace(os.Getenv("MULTICA_TOKEN"))

	// Fail closed whenever invoked inside a daemon task context: if the daemon
	// auth endpoint rejects the task token or is unreachable, refuse to invoke
	// host `gh` rather than silently borrowing personal credentials.
	if daemonPort != "" || taskToken != "" ||
		strings.TrimSpace(os.Getenv("MULTICA_GH_PATH")) != "" ||
		strings.TrimSpace(os.Getenv("MULTICA_GH_PROXY")) == "1" {
		if daemonPort == "" || taskToken == "" {
			fmt.Fprintln(os.Stderr, "[multica] gh blocked: missing active task credential for managed gh proxy")
			cleanup()
			os.Exit(1)
		}
	}

	authResp := ghProxyAuthResponse{Mode: "host"}
	if daemonPort != "" && taskToken != "" {
		resp, err := requestGHProxyAuth(daemonPort, taskToken, info)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[multica] gh auth error: %v\n", err)
			cleanup()
			os.Exit(1)
		}
		authResp = resp
	}

	switch authResp.Mode {
	case "bot":
		if authResp.Token == "" {
			fmt.Fprintln(os.Stderr, "[multica] gh blocked: daemon returned empty bot token")
			cleanup()
			os.Exit(1)
		}
	case "host":
		if os.Getenv(agent.IsolateHostGHEnv) == "1" || os.Getenv("MULTICA_ISOLATED_GH_CONFIG_DIR") != "" {
			return fmt.Errorf("gh blocked: host credentials unavailable in managed mode")
		}
	default:
		reason := authResp.Reason
		if reason == "" {
			reason = "operation is not permitted in this task context"
		}
		fmt.Fprintf(os.Stderr, "[multica] gh blocked: %s\n", reason)
		cleanup()
		os.Exit(1)
	}

	cmdEnv := buildGHEnv(os.Environ(), authResp)
	// The binding check: the environment gh is about to run with.
	if err := checkManagedGH(args, envLookup(cmdEnv)); err != nil {
		return err
	}
	if getenv := envLookup(cmdEnv); getenv("MULTICA_GH_GUARD_DIR") != "" {
		if err := checkGHRemoteRules(args, getenv, ghReadyReader(realGH, cmdEnv, nil)); err != nil {
			return err
		}
	}
	finishDraft := func(bool) {}
	if authResp.Mode == "bot" && isDraftCreate(args) {
		prepared, existing, finish, err := prepareManagedDraft(args, info.RepoURL, daemonPort, taskToken, ghReadyReader(realGH, cmdEnv, nil))
		if err != nil {
			return err
		}
		if existing != "" {
			fmt.Fprintln(os.Stdout, existing)
			return nil
		}
		if err := checkManagedGH(prepared, envLookup(cmdEnv)); err != nil {
			finish(false)
			return err
		}
		args, finishDraft = prepared, finish
	}
	execCmd := exec.Command(realGH, args...)
	execCmd.Env = cmdEnv
	execCmd.Stdin = os.Stdin
	execCmd.Stderr = os.Stderr

	// Only capture stdout for post-command local PR sync on non-App runs
	// (when authResp.Mode != "bot"). Bot-authenticated repos already receive
	// authoritative GitHub App webhooks.
	shouldLocalSync := info.PRMutating && authResp.Mode != "bot" && daemonPort != "" && taskToken != ""
	// For implicit current-branch mutations (`gh pr ready`, `gh pr merge --delete-branch`,
	// `gh pr edit --title ...`, etc.), resolve the target PR number/repo BEFORE
	// the mutating command runs so branch deletion or checkout changes cannot
	// lose the target selector on post-command readback.
	if shouldLocalSync && info.PRSubcommand != "create" && info.TargetPRSelector == "" {
		preResolveCurrentBranchPR(realGH, cmdEnv, cwd, &info)
	}
	var stdoutBuf bytes.Buffer
	if shouldLocalSync {
		execCmd.Stdout = io.MultiWriter(os.Stdout, &stdoutBuf)
	} else {
		execCmd.Stdout = os.Stdout
	}

	runErr := execCmd.Run()
	finishDraft(execCmd.Process != nil)
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			cleanup()
			os.Exit(exitErr.ExitCode())
		}
		return runErr
	}

	if shouldLocalSync {
		syncObservedGHPR(realGH, cmdEnv, cwd, info, stdoutBuf.String(), daemonPort, taskToken)
	}
	return nil
}

func resolveRealGHExecutable() string {
	for _, envKey := range []string{"MULTICA_REAL_GH_PATH", "MULTICA_GH_REAL_BIN"} {
		if explicit := strings.TrimSpace(os.Getenv(envKey)); explicit != "" {
			if info, err := os.Stat(explicit); err == nil && !info.IsDir() && !agent.IsGuardShim(explicit) {
				return explicit
			}
		}
	}
	rawPath := os.Getenv("PATH")
	names := []string{"gh"}
	if runtime.GOOS == "windows" {
		names = []string{"gh.exe", "gh.cmd", "gh.bat", "gh"}
	}
	for _, dir := range filepath.SplitList(rawPath) {
		if dir == "" || strings.EqualFold(filepath.Base(filepath.Clean(dir)), ".multica-shims") {
			continue
		}
		for _, name := range names {
			candidate := filepath.Join(dir, name)
			info, err := os.Stat(candidate)
			if err != nil || info.IsDir() {
				continue
			}
			if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
				continue
			}
			// The guard shim would send the call back here.
			if agent.IsGuardShim(candidate) {
				continue
			}
			return candidate
		}
	}
	return ""
}

func requestDaemonGHAuth(daemonPort, taskToken string, reqBody ghProxyAuthRequest) (ghProxyAuthResponse, error) {
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return ghProxyAuthResponse{}, err
	}
	timeout := 8 * time.Second
	if reqBody.Draft != nil {
		timeout = 45 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	endpoint := fmt.Sprintf("http://127.0.0.1:%s/repo/gh-auth", daemonPort)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return ghProxyAuthResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+taskToken)
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return ghProxyAuthResponse{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
		if res.StatusCode == http.StatusTooManyRequests {
			return ghProxyAuthResponse{Mode: "blocked", Reason: strings.TrimSpace(string(body)), deferred: true}, nil
		}
		return ghProxyAuthResponse{}, fmt.Errorf("daemon gh-auth status %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	var out ghProxyAuthResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&out); err != nil {
		return ghProxyAuthResponse{}, err
	}
	return out, nil
}

// envLookup reads an exec environment the way the child does: last value wins.
func envLookup(env []string) func(string) string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return func(k string) string { return m[k] }
}

func buildGHEnv(base []string, auth ghProxyAuthResponse) []string {
	out := make([]string, 0, len(base)+2)

	for _, kv := range base {
		key, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(key)
		if auth.Mode == "bot" && (upper == "GH_TOKEN" || upper == "GITHUB_TOKEN" || upper == "GH_ENTERPRISE_TOKEN" || upper == "GITHUB_ENTERPRISE_TOKEN") {
			continue
		}
		out = append(out, kv)
	}
	if auth.Mode == "bot" && auth.Token != "" {
		out = append(out, "GH_TOKEN="+auth.Token)
	}
	return out
}

// classifyGHInvocation inspects a `gh` command line, GH_REPO env var, and
// working directory using a single unified target resolver shared by both
// credential routing and local PR sync.
//
// Target repository precedence matches `gh`:
//  1. Explicit `-R` / `--repo` flag
//  2. Positional GitHub URL argument, `gh api repos/<o>/<r>/...`, or `gh repo view/clone <o>/<r>`
//  3. `GH_REPO` environment variable
//  4. Current directory's git remote (`origin`, then `upstream`)
//
// Text/metadata flag values (`--body`, `--comment`, `--title`, `-c`, `-b`,
// `-t`, `-f`, etc.) are NEVER scanned for repository or PR URLs.
func classifyGHInvocation(args []string, envGHRepo, cwd string) ghInvocationInfo {
	var info ghInvocationInfo
	info.OperationKind = "repo"
	var graphqlRead bool
	info.QueryRepoURL, graphqlRead = graphQLQueryRepoURL(args)
	info.ReviewThreadIDs = graphQLReviewThreadIDs(args)

	var positionals []string
	var explicitRepo string
	var positionalRepo string
	var positionalPRNum int
	var positionalPRSelector string
	var apiMethod string
	var apiPayload bool

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if arg == "-R" || arg == "--repo" {
			if i+1 < len(args) {
				explicitRepo = args[i+1]
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "--repo=") {
			explicitRepo = strings.TrimPrefix(arg, "--repo=")
			continue
		}
		if strings.HasPrefix(arg, "-R=") {
			explicitRepo = strings.TrimPrefix(arg, "-R=")
			continue
		}
		// Attached short form `-Rowner/repo` supported by pflag/cobra in `gh`.
		if strings.HasPrefix(arg, "-R") && len(arg) > 2 {
			explicitRepo = arg[2:]
			continue
		}
		// gh api allows the boolean -i before a value flag, e.g. -iXDELETE.
		if len(positionals) > 0 && strings.EqualFold(positionals[0], "api") && strings.HasPrefix(arg, "-i") && len(arg) > 2 {
			arg = "-" + strings.TrimLeft(arg[1:], "i")
		}
		if arg == "-X" || arg == "--method" {
			if i+1 < len(args) {
				apiMethod = strings.ToUpper(strings.TrimSpace(args[i+1]))
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "--method=") {
			apiMethod = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(arg, "--method=")))
			continue
		}
		if strings.HasPrefix(arg, "-X=") {
			apiMethod = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(arg, "-X=")))
			continue
		}
		if len(positionals) >= 1 && strings.EqualFold(positionals[0], "api") && strings.HasPrefix(arg, "-X") && len(arg) > 2 {
			apiMethod = strings.ToUpper(strings.TrimSpace(arg[2:]))
			continue
		}
		if strings.HasPrefix(arg, "-") {
			flag, _, _ := strings.Cut(arg, "=")
			if strings.HasPrefix(flag, "-f") || strings.HasPrefix(flag, "-F") ||
				flag == "--field" || flag == "--raw-field" || flag == "--input" {
				apiPayload = true
			}
			// Skip flag value according to the active (topCmd, subCmd) so
			// boolean short flags like `pr merge -m/-r/-s/-d` or `pr view -c`
			// never swallow a positional PR URL/number, while text flags like
			// `pr close -c <comment>` or `pr create --body <text>` never hijack
			// target resolution.
			var curTop, curSub string
			if len(positionals) >= 1 {
				curTop = strings.ToLower(positionals[0])
			}
			if len(positionals) >= 2 {
				curSub = strings.ToLower(positionals[1])
			}
			if ghFlagTakesValueFor(curTop, curSub, arg) && i+1 < len(args) {
				i++
			}
			continue
		}
		positionals = append(positionals, arg)
	}

	var topCmd, subCmd string
	if len(positionals) >= 1 {
		topCmd = strings.ToLower(positionals[0])
	}
	if len(positionals) >= 2 {
		subCmd = strings.ToLower(positionals[1])
	}

	// Inspect positional target argument (index >= 2 for `<cmd> <subcmd> <target>`).
	if len(positionals) >= 3 && topCmd != "api" {
		targetArg := strings.TrimSpace(positionals[2])
		if m := ghPRURLPattern.FindStringSubmatch(targetArg); len(m) == 4 {
			positionalRepo = fmt.Sprintf("https://github.com/%s/%s", strings.ToLower(m[1]), strings.ToLower(m[2]))
			if n, err := strconv.Atoi(m[3]); err == nil && n > 0 {
				positionalPRNum = n
				positionalPRSelector = strconv.Itoa(n)
			}
		} else if repoFromURL := extractGitHubRepoURL(targetArg); repoFromURL != "" {
			positionalRepo = repoFromURL
		} else if topCmd == "pr" && subCmd != "create" && subCmd != "list" && subCmd != "status" && targetArg != "" {
			if n, err := strconv.Atoi(strings.TrimPrefix(targetArg, "#")); err == nil && n > 0 {
				positionalPRNum = n
				positionalPRSelector = strconv.Itoa(n)
			} else {
				// Preserve explicit branch selectors (e.g. `gh pr edit feature/update`
				// or `gh pr reopen feature/update -R acme/widget`).
				positionalPRSelector = targetArg
			}
		}
	}

	switch topCmd {
	case "secret", "variable", "ssh-key", "gpg-key", "auth", "config", "gist", "org", "codespace", "extension", "project", "copilot", "ruleset":
		info.OperationKind = "host_only"
	case "repo":
		switch subCmd {
		case "create", "delete", "rename", "fork", "archive", "unarchive", "edit", "deploy-key", "set-default", "sync", "autolink", "gitignore", "license":
			info.OperationKind = "host_only"
		case "view", "clone", "list":
			if subCmd == "view" || subCmd == "list" {
				info.ReadBucket = "mixed"
			}
			if len(positionals) >= 3 && positionalRepo == "" {
				if u := normalizeGHRepoSpec(positionals[2]); u != "" {
					positionalRepo = u
				}
			}
		}
	case "api":
		if len(positionals) >= 2 {
			apiPath := strings.TrimSpace(positionals[1])
			if u := extractGitHubRepoFromAPIPath(apiPath); u != "" {
				positionalRepo = u
			}
			if isHostOnlyGitHubAPIPath(apiPath, apiMethod) {
				info.OperationKind = "host_only"
			}
			switch {
			case graphqlRead:
				info.ReadBucket = "graphql"
			case strings.HasPrefix(strings.ToLower(strings.TrimPrefix(apiPath, "/")), "repos/") &&
				(apiMethod == "GET" || (apiMethod == "" && !apiPayload)):
				info.ReadBucket = "core"
			}
		}
	case "issue", "run", "workflow":
		if subCmd == "view" || subCmd == "list" || (topCmd == "issue" && subCmd == "status") {
			info.ReadBucket = "mixed"
		}
	case "pr":
		info.PRSubcommand = subCmd
		info.TargetPRNumber = positionalPRNum
		info.TargetPRSelector = positionalPRSelector
		switch subCmd {
		case "create", "edit", "merge", "close", "reopen", "ready":
			info.PRMutating = true
		case "list", "view", "checks", "diff", "status":
			info.ReadBucket = "mixed"
		}
	}

	// Unified repo target resolution: -R/--repo > positional URL/slug/api > GH_REPO > cwd git remote.
	switch {
	case normalizeGHRepoSpec(explicitRepo) != "":
		info.RepoURL = normalizeGHRepoSpec(explicitRepo)
	case normalizeGHRepoSpec(positionalRepo) != "":
		info.RepoURL = normalizeGHRepoSpec(positionalRepo)
	case normalizeGHRepoSpec(envGHRepo) != "":
		info.RepoURL = normalizeGHRepoSpec(envGHRepo)
	case cwd != "":
		info.RepoURL = detectGitHubRepoFromDir(cwd)
	}
	return info
}

// ghFlagTakesValueFor reports whether flag consumes the next argv token for
// the given `gh <topCmd> <subCmd>` invocation. Short flags are dispatched per
// subcommand because `gh` reuses letters across commands (e.g. `-m/-r/-s/-d`
// are boolean on `pr merge` and `-c` is boolean on `pr view`, whereas `-c`
// takes a comment value on `pr close`).
func ghFlagTakesValueFor(topCmd, subCmd, flag string) bool {
	if strings.Contains(flag, "=") {
		return false
	}
	// Attached short flags like `-b"body"` or `-sd` carry their value inline
	// or are bundled booleans and never consume the next argv token.
	if strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, "--") && len(flag) > 2 {
		return false
	}

	switch topCmd {
	case "pr":
		switch subCmd {
		case "merge":
			switch flag {
			case "-b", "--body", "-F", "--body-file", "-t", "--subject", "--author-email", "--match-head-commit":
				return true
			}
			return false
		case "view":
			switch flag {
			case "--json", "-q", "--jq", "-t", "--template":
				return true
			}
			return false
		case "close", "reopen":
			switch flag {
			case "-c", "--comment":
				return true
			}
			return false
		case "create":
			switch flag {
			case "-t", "--title", "-b", "--body", "-F", "--body-file", "-B", "--base", "-H", "--head",
				"-a", "--assignee", "-l", "--label", "-m", "--milestone", "-p", "--project",
				"-r", "--reviewer", "-T", "--template", "--recover":
				return true
			}
			return false
		case "edit":
			switch flag {
			case "-t", "--title", "-b", "--body", "-F", "--body-file", "-B", "--base",
				"--add-assignee", "--remove-assignee", "--add-label", "--remove-label",
				"--add-project", "--remove-project", "--add-reviewer", "--remove-reviewer",
				"-m", "--milestone":
				return true
			}
			return false
		case "comment", "review":
			switch flag {
			case "-b", "--body", "-F", "--body-file":
				return true
			}
			return false
		case "checkout":
			switch flag {
			case "-b", "--branch":
				return true
			}
			return false
		case "list":
			switch flag {
			case "-A", "--author", "-a", "--assignee", "-B", "--base", "-H", "--head",
				"-l", "--label", "-L", "--limit", "-S", "--search", "-s", "--state",
				"--app", "--json", "-q", "--jq", "-t", "--template":
				return true
			}
			return false
		case "checks":
			switch flag {
			case "-i", "--interval", "--json", "-q", "--jq", "-t", "--template":
				return true
			}
			return false
		case "diff":
			return flag == "--color"
		case "ready":
			return false
		}
	case "issue":
		switch subCmd {
		case "view":
			switch flag {
			case "--json", "-q", "--jq", "-t", "--template":
				return true
			}
			return false
		case "close", "reopen":
			switch flag {
			case "-c", "--comment", "-r", "--reason":
				return true
			}
			return false
		case "comment":
			switch flag {
			case "-b", "--body", "-F", "--body-file":
				return true
			}
			return false
		case "create", "edit":
			switch flag {
			case "-t", "--title", "-b", "--body", "-F", "--body-file",
				"-a", "--assignee", "-l", "--label", "-m", "--milestone", "-p", "--project",
				"-T", "--template",
				"--add-assignee", "--remove-assignee", "--add-label", "--remove-label",
				"--add-project", "--remove-project":
				return true
			}
			return false
		case "list":
			switch flag {
			case "-A", "--author", "-a", "--assignee", "-l", "--label", "-L", "--limit",
				"-m", "--milestone", "-S", "--search", "-s", "--state", "--mention",
				"--app", "--json", "-q", "--jq", "-t", "--template":
				return true
			}
			return false
		}
	case "api":
		switch flag {
		case "-f", "--raw-field", "-F", "--field", "-H", "--header", "--input",
			"-q", "--jq", "-t", "--template", "--cache", "--hostname", "--preview":
			return true
		}
		return false
	case "repo":
		switch subCmd {
		case "view":
			switch flag {
			case "-b", "--branch", "--json", "-q", "--jq", "-t", "--template":
				return true
			}
			return false
		case "create":
			switch flag {
			case "-d", "--description", "-g", "--gitignore", "-h", "--homepage",
				"-l", "--license", "-p", "--template", "-r", "--remote", "-s", "--source", "-t", "--team":
				return true
			}
			return false
		case "list":
			switch flag {
			case "-l", "--language", "-L", "--limit", "--topic", "--visibility",
				"--json", "-q", "--jq", "-t", "--template":
				return true
			}
			return false
		}
	}

	// Fallback for other subcommands (release, run, workflow, secret, etc.):
	// match unambiguous long value flags only so boolean short flags never eat
	// positional arguments.
	switch flag {
	case "--title", "--body", "--body-file", "--comment", "--subject",
		"--notes", "--notes-file", "--description", "--homepage", "--source", "--remote",
		"--field", "--raw-field", "--header", "--input", "--jq", "--template", "--json",
		"--hostname", "--limit", "--search", "--state", "--author", "--env", "--org",
		"--branch", "--workflow":
		return true
	}
	return false
}

func normalizeGHRepoSpec(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if u := extractGitHubRepoURL(s); u != "" {
		return u
	}
	s = strings.TrimPrefix(s, "github.com/")
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".git")
	parts := strings.Split(s, "/")
	if len(parts) == 2 && isSafeGitHubSlug(parts[0]) && isSafeGitHubSlug(parts[1]) {
		return fmt.Sprintf("https://github.com/%s/%s", strings.ToLower(parts[0]), strings.ToLower(parts[1]))
	}
	return ""
}

func extractGitHubRepoURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "git@github.com:") {
		rest := strings.TrimPrefix(s, "git@github.com:")
		rest = strings.TrimSuffix(strings.TrimSuffix(rest, "/"), ".git")
		parts := strings.Split(rest, "/")
		if len(parts) >= 2 && isSafeGitHubSlug(parts[0]) && isSafeGitHubSlug(parts[1]) {
			return fmt.Sprintf("https://github.com/%s/%s", strings.ToLower(parts[0]), strings.ToLower(parts[1]))
		}
		return ""
	}
	parsed, err := url.Parse(s)
	if err != nil || !strings.EqualFold(parsed.Hostname(), "github.com") {
		return ""
	}
	cleanPath := strings.TrimPrefix(parsed.Path, "/")
	parts := strings.Split(cleanPath, "/")
	if len(parts) < 2 {
		return ""
	}
	owner := parts[0]
	repo := strings.TrimSuffix(parts[1], ".git")
	if isSafeGitHubSlug(owner) && isSafeGitHubSlug(repo) {
		return fmt.Sprintf("https://github.com/%s/%s", strings.ToLower(owner), strings.ToLower(repo))
	}
	return ""
}

func extractGitHubRepoFromAPIPath(rawPath string) string {
	p := strings.TrimPrefix(strings.TrimSpace(rawPath), "/")
	if idx := strings.IndexByte(p, '?'); idx >= 0 {
		p = p[:idx]
	}
	if !strings.HasPrefix(strings.ToLower(p), "repos/") {
		return ""
	}
	parts := strings.Split(p, "/")
	if len(parts) < 3 {
		return ""
	}
	owner, repo := parts[1], parts[2]
	if strings.HasPrefix(owner, "{") || strings.HasPrefix(owner, ":") ||
		strings.HasPrefix(repo, "{") || strings.HasPrefix(repo, ":") {
		return ""
	}
	if isSafeGitHubSlug(owner) && isSafeGitHubSlug(repo) {
		return fmt.Sprintf("https://github.com/%s/%s", strings.ToLower(owner), strings.ToLower(repo))
	}
	return ""
}

func isHostOnlyGitHubAPIPath(rawPath, method string) bool {
	p := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(rawPath), "/"))
	if idx := strings.IndexByte(p, '?'); idx >= 0 {
		p = p[:idx]
	}
	if p == "" {
		return false
	}
	if p == "user" || strings.HasPrefix(p, "user/") || p == "orgs" || strings.HasPrefix(p, "orgs/") {
		return true
	}
	if strings.HasPrefix(p, "repos/") {
		parts := strings.Split(p, "/")
		if len(parts) == 3 && (method == http.MethodPatch || method == http.MethodDelete) {
			return true
		}
		if len(parts) >= 4 {
			switch parts[3] {
			case "rulesets", "environments", "hooks", "keys", "collaborators", "teams", "transfer", "pages", "forks", "autolinks":
				return true
			case "branches":
				if len(parts) >= 6 && parts[5] == "protection" {
					return true
				}
			case "actions":
				if len(parts) >= 5 && (parts[4] == "secrets" || parts[4] == "variables" || parts[4] == "permissions") {
					return true
				}
			case "dependabot", "codespaces":
				if len(parts) >= 5 && parts[4] == "secrets" {
					return true
				}
			}
		}
	}
	return false
}

func isSafeGitHubSlug(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func detectGitHubRepoFromDir(cwd string) string {
	for _, remote := range []string{"origin", "upstream"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		cmd := exec.CommandContext(ctx, "git", "-C", cwd, "remote", "get-url", remote)
		out, err := cmd.Output()
		cancel()
		if err != nil {
			continue
		}
		if u := extractGitHubRepoURL(strings.TrimSpace(string(out))); u != "" {
			return u
		}
	}
	return ""
}
