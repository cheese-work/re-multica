package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/internal/prtitle"
	"github.com/multica-ai/multica/server/internal/repoleak"
	"github.com/multica-ai/multica/server/internal/upstreampr"
	"github.com/multica-ai/multica/server/pkg/agent"
)

// ghGuardCmd backs the daemon's `gh` shim. Before gh contacts GitHub it
// refuses a PR into an upstream whose agent fork is one of the task's
// repositories (MULTICA_GH_GUARD_REPOS, set by the daemon), `gh pr create`
// on a branch that adds an agent PR rule to the repository's workflows and,
// with MULTICA_GH_GUARD_TITLES=required (the
// daemon default), a PR title that is not a conventional type(scope): subject
// header with exactly one [squash] or [merge]. It also refuses `gh pr create`
// for an issue's PR whose body has no close-intent line (checkCloseIntent).
var ghGuardCmd = &cobra.Command{
	Use:                "gh-guard -- [gh arguments]",
	Short:              "Check pull requests against agent rules, then run gh",
	Hidden:             true,
	DisableFlagParsing: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		code, err := ghGuard(args, os.Getenv, os.Stdin, os.Stdout, os.Stderr)
		if err != nil {
			return err
		}
		if code != 0 {
			os.Exit(code)
		}
		return nil
	},
}

func init() {
	rootCmd.AddCommand(ghGuardCmd)
}

// ghGuard checks args, then runs the first gh on PATH outside the guard
// directory and returns its exit code.
func ghGuard(args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	args, cleanup, err := defaultPartialIntent(args, getenv, stderr)
	if err != nil {
		return 0, err
	}
	defer cleanup()
	// With the managed proxy next, it decides which gh config the call uses and
	// checks again with that environment.
	check := checkGHRules
	if getenv(agent.ManagedGHProxyEnv) == "1" {
		check = checkBeforeProxy
	}
	if err := check(args, getenv); err != nil {
		return 0, err
	}
	gh, err := findRealGH(getenv("PATH"), getenv("MULTICA_GH_GUARD_DIR"))
	if err != nil {
		return 0, err
	}
	if getenv(agent.ManagedGHProxyEnv) != "1" {
		if err := checkGHAppScope(args, getenv); err != nil {
			return 0, err
		}
		if err := checkGHReady(args, getenv, ghReadyReader(gh, nil, nil)); err != nil {
			return 0, err
		}
	}
	c := exec.Command(gh, args...)
	c.Stdin, c.Stdout, c.Stderr = stdin, stdout, stderr
	return runExitCode(c)
}

// checkBeforeProxy refuses, ahead of the managed proxy's auth request, only
// what both gh configs it can pick refuse: the task's own, and the host config
// that replaces the isolated one outside bot mode.
func checkBeforeProxy(args []string, getenv func(string) string) error {
	err := checkGHRules(args, getenv)
	isolated := strings.TrimSpace(getenv("MULTICA_ISOLATED_GH_CONFIG_DIR"))
	if err == nil || isolated == "" || strings.TrimSpace(getenv("GH_CONFIG_DIR")) != isolated {
		return err
	}
	return checkGHRules(args, func(k string) string {
		if k == "GH_CONFIG_DIR" {
			return getenv("MULTICA_HOST_GH_CONFIG_DIR")
		}
		return getenv(k)
	})
}

// checkGHRules applies the agent PR rules to gh arguments before gh contacts
// GitHub: with MULTICA_GH_GUARD_TITLES=required, exactly one [squash] or
// [merge] in a PR title, and on `gh pr create`, a close-intent line for the
// PR's issue and no agent PR rule added to the repository's workflows.
func checkGHRules(args []string, getenv func(string) string) error {
	refuse := func(err error) error {
		return fmt.Errorf("multica stopped gh before it contacted GitHub: %w", err)
	}
	if reason := ciguard.CheckArgs(append([]string{"gh"}, args...)); reason != "" {
		return refuse(errors.New(reason))
	}
	if repos := getenv("MULTICA_GH_GUARD_REPOS"); repos != "" {
		target := upstreampr.Target(args, getenv, defaultGHRepo)
		if err := upstreampr.Check(target, strings.Split(repos, "\n"), ghDefaultHost(getenv)); err != nil {
			return refuse(err)
		}
	}
	if strings.EqualFold(getenv("MULTICA_GH_GUARD_TITLES"), "required") {
		if err := prtitle.CheckGH(args); err != nil {
			return refuse(err)
		}
	}
	// Help does not skip this: a misread help flag must not open a PR.
	c, err := prtitle.ParseGH(args)
	if c.Command == "create" {
		intent := checkCloseIntent
		if tevoPRDestination(c, getenv) {
			intent = checkTevoBranchIntent
		}
		if err := intent(c, getenv); err != nil {
			return refuse(err)
		}
		if err := checkWorkflows(c); err != nil {
			return refuse(err)
		}
	}
	if err != nil {
		return refuse(err)
	}
	if err := checkDraftCommand(c, args); err != nil {
		return refuse(err)
	}
	return nil
}

// ghDefaultHost returns the host gh uses for a target that names none: GH_HOST,
// else the only host in its hosts.yml, else "" (github.com). getenv must be the
// environment gh will run with.
func ghDefaultHost(getenv func(string) string) string {
	if h := strings.TrimSpace(getenv("GH_HOST")); h != "" {
		return h
	}
	dir := getenv("GH_CONFIG_DIR")
	if dir == "" {
		if x := getenv("XDG_CONFIG_HOME"); x != "" {
			dir = filepath.Join(x, "gh")
		} else if a := getenv("AppData"); runtime.GOOS == "windows" && a != "" {
			dir = filepath.Join(a, "GitHub CLI")
		} else {
			home := getenv("HOME")
			if runtime.GOOS == "windows" {
				home = getenv("USERPROFILE")
			}
			if home == "" {
				return ""
			}
			dir = filepath.Join(home, ".config", "gh")
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if err != nil {
		return ""
	}
	var hosts map[string]any
	if yaml.Unmarshal(data, &hosts) != nil || len(hosts) != 1 {
		return ""
	}
	for h := range hosts {
		return h
	}
	return ""
}

// checkManagedGH applies the same rules on the managed gh entry points
// (`multica gh`, `multica repo gh-proxy` behind MULTICA_GH_PATH, and the warm
// gh relay), which run gh without the PATH shim. The daemon marks a task whose
// gh guard is on with MULTICA_GH_GUARD_DIR; without it (MULTICA_GH_GUARD=off on
// the daemon, or no task) the entry points behave as before.
func checkManagedGH(args []string, getenv func(string) string) error {
	if strings.TrimSpace(getenv("MULTICA_GH_GUARD_DIR")) == "" {
		return nil
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if err := checkGHRules(args, getenv); err != nil {
		return err
	}
	return checkGHAppScope(args, getenv)
}

// runGHRelayHelper is the warm gh relay (`multica __multica-gh-relay <gh>
// args...`) with the agent PR rules checked before the token is read.
func runGHRelayHelper(args []string, stderr io.Writer) int {
	if len(args) > 1 {
		if err := checkManagedGH(args[1:], os.Getenv); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if len(args) > 1 {
		if err := checkManagedGHReady(args[1:], "__multica-gh-relay", args[0]); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	return agent.RunGHRelay(args)
}

var (
	parenthesized = regexp.MustCompile(`\(([^()]*)\)`)
	issueKey      = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-[0-9]+\b`)
	htmlComment   = regexp.MustCompile(`(?s)<!--.*?-->`)
	// Standard names shaped like an issue key: UTF-8, SHA-256, CVE-2026-1234.
	standardName = regexp.MustCompile(`^(?:AES|CRC|CVE|CWE|ECMA|HTTP|IEEE|ISO|PEP|RFC|RSA|SHA|SSL|TLS|UCS|UTF)-`)
)

// defaultPartialIntent supplies a safe reference only when the task identity and
// every title key agree on one issue. Never change the caller's body file.
func defaultPartialIntent(args []string, getenv func(string) string, stderr io.Writer) ([]string, func(), error) {
	noop := func() {}
	c, err := prtitle.ParseGH(args)
	if err != nil || c.Command != "create" || c.Help || tevoPRDestination(c, getenv) {
		return args, noop, nil
	}
	for _, flag := range []string{"fill", "fill-first", "fill-verbose"} {
		if value, ok := c.Flag(flag); ok && value != "false" {
			return args, noop, nil
		}
	}
	id := strings.TrimSpace(getenv("MULTICA_ISSUE_IDENTIFIER"))
	if !issueKey.MatchString(id) || issueKey.FindString(id) != id {
		return args, noop, nil
	}
	title, _ := c.Flag("title")
	for _, group := range parenthesized.FindAllStringSubmatch(title, -1) {
		for _, key := range issueKey.FindAllString(group[1], -1) {
			if !standardName.MatchString(key) && key != id {
				return args, noop, nil
			}
		}
	}
	if checkCloseIntent(c, getenv) == nil {
		return args, noop, nil
	}
	body, err := prBody(c)
	if err != nil {
		return args, noop, nil
	} // Keep unreadable files/streams fail-closed.
	if regexp.MustCompile(`(?im)^[ \t]*(?:[-*][ \t]+)?(?:closes|fixes|resolves|part of):?[ \t]+[A-Z][A-Z0-9]*-[0-9]+\b`).MatchString(htmlComment.ReplaceAllString(body, "")) {
		return args, noop, nil
	}

	f, err := os.CreateTemp("", "multica-pr-body-*.md")
	if err != nil {
		return nil, noop, err
	}
	cleanup := func() { _ = os.Remove(f.Name()) }
	_, err = io.WriteString(f, body+"\n\nPart of "+id+"\n")
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		cleanup()
		return nil, noop, err
	}
	if stderr != nil {
		fmt.Fprintf(stderr, "multica: added Part of %s to the PR body\n", id)
	}
	return append(append([]string{}, args...), "--body-file", f.Name()), cleanup, nil
}

func defaultGHRepo() string {
	config, _ := gitOutput("", "config", "--get-regexp", `^remote\..*\.(url|gh-resolved)$`)
	return upstreampr.BaseRemote(config)
}

func tevoPRDestination(c prtitle.Call, getenv func(string) string) bool {
	repo, explicit := c.Flag("repo")
	if !explicit {
		repo = getenv("GH_REPO")
		if repo == "" {
			repo = defaultGHRepo()
		}
	}
	host := ghDefaultHost(getenv)
	if host != "" && !strings.EqualFold(host, "github.com") && strings.Count(repo, "/") == 1 && !strings.Contains(repo, ":") {
		return false
	}
	spec := normalizeGHRepoSpec(repo)
	if spec == "" {
		if host, name := upstreampr.Split(repo); host == "github.com" {
			spec = normalizeGHRepoSpec(name)
		}
	}
	return strings.HasPrefix(spec, "https://github.com/tevo-studio/")
}

var tevoTrackingKey = regexp.MustCompile(`(?i)\b(?:RC|MUL|CHE)-[0-9]+\b`)

func checkTevoBranchIntent(c prtitle.Call, getenv func(string) string) error {
	if c.Help {
		return nil
	}
	title, titled := c.Flag("title")
	_, inlineBody := c.Flag("body")
	_, fileBody := c.Flag("body-file")
	for _, flag := range []string{"fill", "fill-first", "fill-verbose", "editor", "web", "template", "recover"} {
		if value, ok := c.Flag(flag); ok && value != "false" {
			return errors.New("pass a literal PR title and body or a regular body file")
		}
	}
	body, err := prBody(c)
	if !titled || strings.TrimSpace(title) == "" || (!inlineBody && !fileBody) || err != nil {
		return errors.New("pass a literal PR title and body or a regular body file")
	}
	if tevoTrackingKey.MatchString(title) || tevoTrackingKey.MatchString(body) {
		return errors.New("keep the tracking key in the PR head branch")
	}
	expected := strings.TrimSpace(getenv("MULTICA_ISSUE_IDENTIFIER"))
	valid := func(branch string) bool {
		keys := tevoTrackingKey.FindAllString(strings.ToUpper(branch), -1)
		return len(keys) == 1 && strings.HasPrefix(keys[0], "RC-") &&
			(expected == "" || strings.EqualFold(expected, keys[0]))
	}
	head, explicit := c.Flag("head")
	if explicit {
		head = head[strings.LastIndex(head, ":")+1:]
	} else {
		head, _ = gitOutput("", "symbolic-ref", "--quiet", "--short", "HEAD")
		upstream, _ := gitOutput("", "rev-parse", "--symbolic-full-name", "@{upstream}")
		if upstream = strings.TrimSpace(upstream); upstream != "" {
			branch := strings.TrimPrefix(upstream, "refs/heads/")
			if remote, ok := strings.CutPrefix(upstream, "refs/remotes/"); ok {
				_, branch, _ = strings.Cut(remote, "/")
			}
			if !valid(branch) {
				return errors.New("give the PR head branch explicitly with the matching tracking key")
			}
		}
	}
	if !valid(strings.TrimSpace(head)) {
		return errors.New("the PR head branch must contain one matching RC tracking key")
	}
	return nil
}

// checkCloseIntent applies to a PR for an issue: one named by
// MULTICA_ISSUE_IDENTIFIER or by a key in parentheses in the title that is
// not a standard name. Its body
// needs a line that starts with Closes, Fixes, Resolves or, for partial work,
// Part of, followed by one of those IDs.
func checkCloseIntent(c prtitle.Call, getenv func(string) string) error {
	title, titled := c.Flag("title")
	if c.Help && !titled {
		return nil
	}
	var ids []string
	if id := strings.TrimSpace(getenv("MULTICA_ISSUE_IDENTIFIER")); id != "" {
		ids = append(ids, id)
	}
	for _, group := range parenthesized.FindAllStringSubmatch(title, -1) {
		for _, key := range issueKey.FindAllString(group[1], -1) {
			if !standardName.MatchString(key) {
				ids = append(ids, key)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	body, err := prBody(c)
	if err == nil {
		body = htmlComment.ReplaceAllString(body, "")
		for _, id := range ids {
			line := `(?im)^[ \t]*(?:[-*][ \t]+)?(?:closes|fixes|resolves|part of):?[ \t]+` + regexp.QuoteMeta(id) + `\b`
			if regexp.MustCompile(line).MatchString(body) {
				return nil
			}
		}
		err = errors.New("PR body has no close-intent line for " + ids[0])
	}
	return fmt.Errorf(`%w: pass --body or --body-file <path> with "Closes %s" on its own line, or "Part of %s" if this PR is only part of the issue`, err, ids[0], ids[0])
}

// prBody returns the body gh would send: --body-file wins over --body. Only a
// regular file is read, so the check never drains a stream gh still needs.
func prBody(c prtitle.Call) (string, error) {
	file, _ := c.Flag("body-file")
	if file == "" {
		body, _ := c.Flag("body")
		return body, nil
	}
	if info, err := os.Stat(file); file == "-" || err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("Multica cannot check the PR body in --body-file %q, which is not a readable regular file", file)
	}
	b, err := os.ReadFile(file)
	return string(b), err
}

// checkWorkflows compares the workflow and action files of every head gh may
// use (the local and origin branch named by --head, else HEAD and its
// upstream) with their merge base against the PR base: --base, else gh's
// branch.<head>.gh-merge-base, else origin/HEAD. Git runs from the repo root.
func checkWorkflows(c prtitle.Call) error {
	root, err := gitOutput("", "rev-parse", "--show-toplevel")
	if err != nil {
		return errors.New("run gh pr create inside the repository checkout so Multica can check its workflows")
	}
	root = strings.TrimSpace(root)
	branch, _ := gitOutput(root, "symbolic-ref", "--short", "-q", "HEAD")
	heads := []string{resolveRef(root, "HEAD"), resolveRef(root, "HEAD@{upstream}")}
	if h, ok := c.Flag("head"); ok {
		branch = h[strings.LastIndex(h, ":")+1:]
		heads = []string{resolveRef(root, "refs/heads/"+branch), resolveRef(root, "refs/remotes/origin/"+branch)}
		if heads[0] == "" && heads[1] == "" {
			return fmt.Errorf("--head %s is not a local or origin branch: fetch it so Multica can check its workflows", h)
		}
	}
	b, ok := c.Flag("base")
	if !ok {
		b, _ = gitOutput(root, "config", "--get", "branch."+strings.TrimSpace(branch)+".gh-merge-base")
		b, ok = strings.TrimSpace(b), strings.TrimSpace(b) != ""
	}
	base := resolveRef(root, "refs/remotes/origin/HEAD")
	if ok {
		base = resolveRef(root, "refs/remotes/origin/"+b, "refs/heads/"+b)
	}
	if base == "" {
		return errors.New("cannot tell the PR base branch: pass --base <branch> (fetched from origin) or run `git remote set-head origin --auto`")
	}
	for _, head := range heads {
		if head == "" {
			continue
		}
		files, err := workflowFiles(root, base, head)
		if err == nil {
			err = repoleak.Check(files)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// workflowFiles reads each workflow and action file head adds or modifies
// since its merge base with base, at both ends. Paths are NUL-delimited.
func workflowFiles(root, base, head string) ([]repoleak.File, error) {
	mb, err := gitOutput(root, "merge-base", base, head)
	if err != nil {
		return nil, fmt.Errorf("no merge base between the PR base and head: %w", err)
	}
	mb = strings.TrimSpace(mb)
	names, err := gitOutput(root, "diff", "-z", "--name-status", "--no-renames", mb, head, "--", ".github/workflows", ".github/actions")
	if err != nil {
		return nil, fmt.Errorf("git diff: %w", err)
	}
	var files []repoleak.File
	fields := strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		status, file := fields[i], fields[i+1]
		if status == "D" || !repoleak.Guarded(file) {
			continue
		}
		f := repoleak.File{Path: file, InBase: status != "A"}
		if f.Head, err = gitOutput(root, "show", head+":"+file); err == nil && f.InBase {
			f.Base, err = gitOutput(root, "show", mb+":"+file)
		}
		if err != nil {
			return nil, fmt.Errorf("git show %s: %w", file, err)
		}
		files = append(files, f)
	}
	return files, nil
}

func resolveRef(root string, refs ...string) string {
	for _, ref := range refs {
		if sha, err := gitOutput(root, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			return strings.TrimSpace(sha)
		}
	}
	return ""
}

func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return string(out), err
}

// findRealGH skips guardDir, which holds the shim that called us.
func findRealGH(pathList, guardDir string) (string, error) {
	return findRealTool("gh", pathList, guardDir)
}

// findRealTool returns the first executable name on PATH outside the guard
// directory that is not a guard shim, so a shim never runs a shim again, even
// without guardDir.
func findRealTool(name, pathList, guardDir string) (string, error) {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	guard, _ := os.Stat(guardDir)
	for _, dir := range filepath.SplitList(pathList) {
		if dir == "" {
			continue
		}
		if info, err := os.Stat(dir); err != nil || (guard != nil && os.SameFile(info, guard)) {
			continue
		}
		path := filepath.Join(dir, name)
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0o111 != 0) && !agent.IsGuardShim(path) {
			return path, nil
		}
	}
	return "", fmt.Errorf("%s not found on PATH outside the Multica gh guard", name)
}
