package ciguard

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/prtitle"
	"github.com/multica-ai/multica/server/internal/upstreampr"
)

// GitHubTextGuardPathEnv is set by the daemon operator to the absolute path
// of a trusted Python policy and its adjacent dependencies.
const GitHubTextGuardPathEnv = "MULTICA_GITHUB_TEXT_GUARD_PATH"

const textGuardUnavailable = "GitHub text guard unavailable; retry when the daemon's policy is available."

// CheckGitHubText runs the policy with the effective shell cwd. The shell
// command is passed as data, and policy output is discarded to avoid echoing
// rejected text, local paths, or credentials into the conversation.
func CheckGitHubText(command, cwd string) string {
	// This is a coarse hint, not a shell parser. A configured policy decides
	// which commands it inspects. Quoting and expansion may assemble a tool
	// name without any literal executable name in the input.
	if !strings.ContainsAny(command, "$`\\\"'") &&
		!slices.ContainsFunc([]string{"git", "gh", "curl", "wget", "multica"}, func(tool string) bool {
			return strings.Contains(command, tool)
		}) {
		return ""
	}
	unavailable := func() string {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if guardedTextWrite(ctx, command, cwd, os.Getenv("GH_REPO"), 0) {
			return textGuardUnavailable
		}
		return ""
	}
	path := os.Getenv(GitHubTextGuardPathEnv)
	if !filepath.IsAbs(path) {
		return unavailable()
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return unavailable()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	event, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"tool_name":       "Bash",
		"cwd":             cwd,
		"tool_input":      map[string]string{"command": command},
	})
	cmd := exec.CommandContext(ctx, "python3", "-I", path)
	cmd.Dir = cwd
	cmd.Stdin = strings.NewReader(string(event))
	cmd.WaitDelay = 100 * time.Millisecond
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 2 {
			return "GitHub text guard refused this write. Use clean, explicit text and keep the tracking key in the head branch."
		}
		return unavailable()
	}
	return ""
}

var textWriteVerbs = map[string][]string{
	"pr":      {"create", "new", "edit", "comment", "review", "close", "reopen", "merge"},
	"issue":   {"create", "edit", "comment", "close", "reopen"},
	"release": {"create", "edit"},
}

var textGraphQLOwner = regexp.MustCompile(`(?i)\bowner["']?\s*[:=]\s*["']?([a-z0-9_-]+)`)

var textRESTPath = regexp.MustCompile(`(?i)^(?:/api/v3)?/?repos/([^/]+/[^/]+)/(?:issues|pulls|releases|git/commits)(?:/|$)`)

// Inspect substitutions within double quotes on the unavailable-policy path.
var textSubstitution = regexp.MustCompile(`'[^']*'|"(?:\\.|[^"\\])*?(?:\$\(([^()]*)\)|` + "`([^`]+)`" + `)`)

func guardedTextWrite(ctx context.Context, command, cwd, ghRepo string, depth int) bool {
	for _, segment := range segments(strings.ReplaceAll(command, "\\\n", "")) {
		if depth < 3 {
			for _, m := range textSubstitution.FindAllStringSubmatch(segment, -1) {
				if script := cmp.Or(m[1], m[2]); script != "" && guardedTextWrite(ctx, script, cwd, ghRepo, depth+1) {
					return true
				}
			}
		}
		_, words := gradleShellWords(segment)
		repo := ghRepo
		for _, word := range words {
			if value, ok := strings.CutPrefix(word, "GH_REPO="); ok {
				repo = value
			}
			if !assignment.MatchString(word) && !commandPrefixes[word] {
				break
			}
		}
		words, _ = unwrapCommandWords(words)
		if len(words) == 0 {
			continue
		}
		base, args := filepath.Base(words[0]), words[1:]
		// Wrapper options can precede the executable after common command
		// prefixes (for example env -u NAME or sudo -E) have been removed.
		if strings.HasPrefix(base, "-") || slices.Contains([]string{"nice", "stdbuf", "xargs", "find", "setsid", "caffeinate"}, base) {
			i := slices.IndexFunc(args, func(word string) bool {
				return slices.Contains([]string{"gh", "git", "curl", "wget", "$MULTICA_GH_PATH", "${MULTICA_GH_PATH}"}, filepath.Base(word))
			})
			if i >= 0 {
				base, args = filepath.Base(args[i]), args[i+1:]
			}
		}
		if base == "cd" && len(args) == 1 {
			cwd = gradlePath(args[0], cwd, os.Getenv("HOME"), "")
			continue
		}
		if depth < 3 {
			nested := gradleNestedScript(words)
			if base == "eval" {
				nested = strings.Join(args, " ")
			}
			if nested != "" && guardedTextWrite(ctx, nested, cwd, repo, depth+1) {
				return true
			}
		}
		if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
			continue
		}
		if base == "git" {
			if guardedCommit(ctx, cwd, args) {
				return true
			}
			continue
		}
		switch base {
		case "multica", "$MULTICA_CLI_PATH", "${MULTICA_CLI_PATH}":
			if len(args) == 0 || args[0] != "gh" {
				continue
			}
			args = args[1:]
		case "curl", "wget":
			if guardedHTTPText(args) {
				return true
			}
			continue
		case "gh", "gh-guard", "gh.exe", "$MULTICA_GH_PATH", "${MULTICA_GH_PATH}":
			if len(args) > 0 && args[0] == "--" {
				args = args[1:]
			}
		default:
			if base == "pr" {
				// After the segmenter split a command substitution in the
				// executable position, the remaining segment starts at pr.
				args = words
			} else if !strings.HasPrefix(base, "$") || !slices.Contains(args, "pr") {
				continue
			}
		}
		if guardedGHText(ctx, cwd, repo, args) {
			return true
		}
	}
	return false
}

func guardedCommit(ctx context.Context, cwd string, args []string) bool {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		flag := args[0]
		args = args[1:]
		if (flag == "-C" || flag == "-c") && len(args) > 0 {
			if flag == "-C" {
				cwd = gradlePath(args[0], cwd, os.Getenv("HOME"), "")
			}
			args = args[1:]
		}
	}
	if len(args) == 0 || args[0] != "commit" {
		return false
	}
	remotes, _ := secretGit(ctx, cwd, "remote", "-v")
	for _, line := range strings.Split(remotes, "\n") {
		if fields := strings.Fields(line); len(fields) > 1 && guardedTextRepo(fields[1]) {
			return true
		}
	}
	return false
}

func guardedGHText(ctx context.Context, cwd, repo string, args []string) bool {
	current := func() string {
		if repo != "" {
			return repo
		}
		config, _ := secretGit(ctx, cwd, "config", "--get-regexp", `^remote\..*\.(url|gh-resolved)$`)
		return upstreampr.BaseRemote(config)
	}
	method, endpoint, apiHost := upstreampr.ParseAPI(args)
	if endpoint != "" {
		if method == "GET" || method == "HEAD" {
			return false
		}
		u, err := url.Parse(endpoint)
		if err != nil {
			return false
		}
		host := cmp.Or(u.Host, apiHost, os.Getenv("GH_HOST"), "github.com")
		if match := textRESTPath.FindStringSubmatch(u.Path); match != nil {
			target := match[1]
			if strings.ContainsAny(target, "{:") {
				owner, name, _ := strings.Cut(upstreampr.Name(current()), "/")
				target = strings.NewReplacer("{owner}", owner, ":owner", owner, "{repo}", name, ":repo", name).Replace(target)
			}
			return guardedTextRepo(host + "/" + target)
		}
		if strings.Trim(u.Path, "/") != "graphql" || host != "github.com" && host != "api.github.com" {
			return false
		}
		for _, arg := range args {
			if match := textGraphQLOwner.FindStringSubmatch(arg); match != nil && guardedTextRepo(match[1]+"/example") {
				return true
			}
		}
		return guardedTextRepo(current())
	}

	// Read the destination flag with the same parser as the managed gh guard.
	call, _ := prtitle.ParseGH(args)
	target, _ := call.Flag("repo")
	for i := 0; i+1 < len(args); i++ {
		verb := i + 1
		for verb < len(args) {
			flag := args[verb]
			if flag == "-R" || flag == "--repo" {
				verb += 2
			} else if strings.HasPrefix(flag, "--repo=") || strings.HasPrefix(flag, "-R") {
				verb++
			} else {
				break
			}
		}
		if verb >= len(args) || !slices.Contains(textWriteVerbs[args[i]], args[verb]) {
			continue
		}
		// A PR or issue URL can be the first positional target. Never treat
		// a URL in a title or body as the repository selector.
		pos := args[verb+1:]
		if args[i] == "pr" {
			pos = call.Args
		}
		if len(pos) > 0 {
			u, err := url.Parse(pos[0])
			if err == nil && (u.Scheme == "https" || u.Scheme == "http") {
				if parts := strings.SplitN(strings.TrimPrefix(u.Path, "/"), "/", 4); len(parts) == 4 &&
					slices.Contains([]string{"pull", "issues", "releases"}, parts[2]) {
					return guardedTextRepo(u.Host + "/" + parts[0] + "/" + parts[1])
				}
			}
		}
		if target == "" {
			target = current()
		}
		if host := os.Getenv("GH_HOST"); host != "" && strings.Count(target, "/") == 1 {
			target = host + "/" + target
		}
		return guardedTextRepo(target)
	}
	return false
}

func guardedHTTPText(args []string) bool {
	writes := slices.ContainsFunc(args, func(arg string) bool {
		return strings.HasPrefix(arg, "-d") || strings.HasPrefix(arg, "-F") || strings.HasPrefix(arg, "-X") ||
			strings.HasPrefix(arg, "--data") || strings.HasPrefix(arg, "--request") ||
			strings.HasPrefix(arg, "--json") || strings.HasPrefix(arg, "--form")
	})
	if !writes {
		return false
	}
	for _, arg := range args {
		u, err := url.Parse(arg)
		if err != nil || u.Host == "" {
			continue
		}
		if match := textRESTPath.FindStringSubmatch(u.Path); match != nil && guardedTextRepo(u.Host+"/"+match[1]) {
			return true
		}
	}
	return false
}

func guardedTextRepo(repo string) bool {
	host, name := upstreampr.Split(repo)
	owner, _, _ := strings.Cut(name, "/")
	return cmp.Or(host, "github.com") == "github.com" && owner == "tevo-studio"
}
