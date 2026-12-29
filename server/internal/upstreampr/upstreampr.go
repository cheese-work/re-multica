// Package upstreampr stops agents from opening a pull request in an upstream
// repository owner/name when the task's repositories include its agent fork
// owner/name-fork. Agent PRs go to the fork; the upstream is updated only by
// the fork's promotion workflow. Nothing is configured per repository.
package upstreampr

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/multica-ai/multica/server/internal/prtitle"
)

// Name returns "owner/repo" in lowercase for OWNER/REPO, HOST/OWNER/REPO, an
// https or ssh URL, or an scp-style git@host:owner/repo; "" otherwise.
func Name(s string) string {
	_, name := Split(s)
	return name
}

// Split returns the normalized host and lowercase owner/repo of a repository
// reference. The host is empty for an unqualified reference.
func Split(s string) (host, name string) {
	s = strings.TrimSpace(s)
	if _, rest, ok := strings.Cut(s, "://"); ok {
		s = rest
	} else if at, rest, ok := strings.Cut(s, ":"); ok && !strings.Contains(at, "/") {
		s = at + "/" + rest // git@host:owner/repo
	}
	s = strings.TrimSuffix(strings.TrimSuffix(strings.TrimRight(s, "/"), ".git"), "/")
	parts := strings.Split(s, "/")
	if len(parts) < 2 || len(parts) > 3 || parts[len(parts)-2] == "" || parts[len(parts)-1] == "" {
		return "", ""
	}
	if len(parts) == 3 {
		host = normalizeHost(parts[0])
	}
	return host, strings.ToLower(parts[len(parts)-2] + "/" + parts[len(parts)-1])
}

// normalizeHost folds the other names of github.com into it. A host without a
// dot, or github.com-<account>, is an ssh config alias, which gh resolves; read
// as github.com so an aliased remote cannot slip past the guard.
func normalizeHost(h string) string {
	h = strings.ToLower(h[strings.LastIndex(h, "@")+1:])
	h, _, _ = strings.Cut(h, ":")
	switch {
	case h == "api.github.com", h == "ssh.github.com", h == "www.github.com",
		strings.HasPrefix(h, "github.com-"), h != "" && !strings.Contains(h, "."):
		return "github.com"
	}
	return h
}

// gh 2.108 `gh api` flags that take a value; every other flag is a bool.
var apiValueFlags = map[string]string{"X": "method", "F": "field", "f": "raw-field", "H": "header", "q": "jq", "t": "template", "p": "preview",
	"method": "method", "field": "field", "raw-field": "raw-field", "header": "header", "jq": "jq", "template": "template",
	"preview": "preview", "input": "input", "hostname": "hostname", "cache": "cache"}

var (
	pullsEndpoint = regexp.MustCompile(`^/?(?:https?://([^/]+)/(?:api/v3/)?)?repos/([^/]+)/([^/]+)/pulls/?(?:\?.*)?$`)
	// gh api fills both forms from the current repository.
	repoPlaceholder = regexp.MustCompile(`\{(?:owner|repo)\}|:(?:owner|repo)\b`)
)

// Target returns the repository that gh opens a pull request in, or "" when
// args do not open one: `gh pr create|new` (-R/--repo, else GH_REPO, else
// current) and a `gh api` POST to repos/{owner}/{repo}/pulls. current returns
// gh's default repository and is called only when needed.
func Target(args []string, getenv func(string) string, current func() string) string {
	if c, _ := prtitle.ParseGH(args); c.Command == "create" {
		if r, ok := c.Flag("repo"); ok {
			return r
		}
		if r := getenv("GH_REPO"); r != "" {
			return r
		}
		return current()
	}
	method, endpoint, hostname := ParseAPI(args)
	m := pullsEndpoint.FindStringSubmatch(endpoint)
	if !strings.EqualFold(method, "POST") || m == nil {
		return ""
	}
	target := m[2] + "/" + m[3]
	if repoPlaceholder.MatchString(target) {
		cur := getenv("GH_REPO")
		if cur == "" {
			cur = current()
		}
		o, r, _ := strings.Cut(Name(cur), "/")
		target = repoPlaceholder.ReplaceAllStringFunc(target, func(p string) string {
			if strings.Contains(p, "owner") {
				return o
			}
			return r
		})
	}
	if m[1] != "" {
		hostname = m[1] // a full URL endpoint wins over --hostname
	}
	if hostname != "" {
		target = hostname + "/" + target
	}
	return target
}

// BaseRemote picks gh's default repository from `git config --get-regexp
// ^remote\..*\.(url|gh-resolved)$` output: the remote marked gh-resolved
// (base, or the owner/repo it names), else the first of upstream, github,
// origin, else the first remote listed. It returns the remote's URL.
func BaseRemote(config string) string {
	urls := map[string]string{}
	var names []string
	resolved := ""
	for _, line := range strings.Split(config, "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		if remote, ok := strings.CutSuffix(strings.TrimPrefix(key, "remote."), ".url"); ok {
			if _, seen := urls[remote]; !seen {
				names = append(names, remote)
			}
			urls[remote] = value
		} else if remote, ok := strings.CutSuffix(strings.TrimPrefix(key, "remote."), ".gh-resolved"); ok && resolved == "" {
			resolved = remote
			if value != "base" {
				return value
			}
		}
	}
	if resolved != "" {
		return urls[resolved]
	}
	for _, name := range []string{"upstream", "github", "origin"} {
		if slices.Contains(names, name) {
			return urls[name]
		}
	}
	if len(names) > 0 {
		return urls[names[0]]
	}
	return ""
}

// Check refuses target when repos (URLs or names) include target's -fork
// sibling under the same owner on the same host. ghHost (GH_HOST) is the host
// of a reference that names none; empty means github.com.
func Check(target string, repos []string, ghHost string) error {
	if ghHost = normalizeHost(ghHost); ghHost == "" {
		ghHost = "github.com"
	}
	id := func(s string) (string, string) {
		host, name := Split(s)
		if host == "" {
			host = ghHost
		}
		return host, name
	}
	host, t := id(target)
	if t == "" {
		return nil
	}
	for _, r := range repos {
		if h, name := id(r); h == host && name == t+"-fork" {
			return fmt.Errorf("refused: agent PRs go to %s-fork (base main); %s is updated only by the fork promotion workflow.", t, t)
		}
	}
	return nil
}

// ParseAPI returns the HTTP method, endpoint and host from a gh api invocation.
func ParseAPI(args []string) (method, endpoint, hostname string) {
	if len(args) == 0 || args[0] != "api" {
		return "", "", ""
	}
	params := false
	for i := 1; i < len(args); i++ {
		a := args[i]
		name, v, hasValue := "", "", false
		switch {
		case a == "--":
			if endpoint == "" && i+1 < len(args) {
				endpoint = args[i+1]
			}
			i = len(args)
			continue
		case strings.HasPrefix(a, "--"):
			name, v, hasValue = strings.Cut(a[2:], "=")
		case len(a) > 1 && a[0] == '-':
			// A cluster such as -iX: bools, then one value flag (rest or next).
			for j := 1; j < len(a); j++ {
				name = a[j : j+1]
				rest := a[j+1:]
				if _, ok := apiValueFlags[name]; ok {
					v, hasValue = strings.TrimPrefix(rest, "="), rest != ""
					break
				}
				if strings.HasPrefix(rest, "=") {
					break // a bool with an explicit value
				}
			}
		default:
			if endpoint == "" {
				endpoint = a
			}
			continue
		}
		long, takesValue := apiValueFlags[name]
		if !takesValue {
			continue
		}
		if !hasValue && i+1 < len(args) {
			i++
			v = args[i]
		}
		switch long {
		case "method":
			method = v
		case "hostname":
			hostname = v
		case "field", "raw-field", "input":
			params = true
		}
	}
	if method == "" {
		method = "GET"
		if params {
			method = "POST"
		}
	}
	return strings.ToUpper(method), endpoint, hostname
}
