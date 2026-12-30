package ciguard

import (
	"context"
	"fmt"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mattn/go-shellwords"
)

var classicToken = regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36}\b`)
var fineToken = regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{82}\b`)
var privateKey = regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`)
var shortCommitOption = regexp.MustCompile(`^-([anqsv]*)(?:([mFS])(.*))?$`)
var addedLine = regexp.MustCompile(`\+(\d+)`)

// CheckGitWrites checks push destinations and scans literal git commit/push additions.
// Only the scope check reads remote policy, through the task GH proxy. Like the command guard, this is not a shell sandbox: aliases,
// generated scripts and runtime expansions require repository push protection.
// The complete scan has a budget shorter than the managed Codex hook timeout.
func CheckGitWrites(command, cwd string, scope AppScope) string {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	return checkSecrets(ctx, command, cwd, false, scope)
}

const scanUnavailable = "secret-guard: scan unavailable; run index/history changes and commit/push as separate calls; verify local remote refs"

func checkSecrets(ctx context.Context, command, cwd string, dirty bool, scope AppScope) string {
	// Keep descriptor redirects intact while splitting command separators.
	protected := strings.NewReplacer(">&", ">\x01", "<&", "<\x01", "&>", "\x01>").Replace(command)
	for _, segment := range segments(protected) {
		segment = strings.ReplaceAll(segment, "\x01", "&")
		words, err := shellwords.Parse(segment)
		if err != nil {
			if strings.Contains(segment, "git") {
				return scanUnavailable
			}
			continue
		}
		words, _ = unwrapCommandWords(words)
		if len(words) == 0 {
			continue
		}
		if words[0] == "cd" && len(words) == 2 {
			cwd = gradlePath(words[1], cwd, "", "")
			continue
		}
		if shells[filepath.Base(words[0])] {
			for i, flag := range words[1:] {
				if strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, "--") && strings.Contains(flag, "c") && i+2 < len(words) {
					script := i + 2
					for script < len(words) && strings.HasPrefix(words[script], "-") {
						flag := words[script]
						script++
						if flag == "--" {
							break
						}
						if flag == "-o" || flag == "-O" {
							script++
						}
					}
					if script >= len(words) {
						break
					}
					if why := checkSecrets(ctx, words[script], cwd, dirty, scope); why != "" {
						return why
					}
					break
				}
			}
			dirty = true
			continue
		}
		if filepath.Base(words[0]) != "git" {
			continue
		}
		args, where, unsupported := words[1:], cwd, false
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			option := args[0]
			args = args[1:]
			switch option {
			case "-C":
				if len(args) == 0 {
					return scanUnavailable
				}
				where = gradlePath(args[0], where, "", "")
				args = args[1:]
			case "--no-pager", "--paginate":
			default:
				unsupported = true
				if slices.Contains([]string{"-c", "--git-dir", "--work-tree"}, option) && len(args) > 0 {
					args = args[1:]
				}
			}
		}
		if len(args) == 0 {
			continue
		}
		action := args[0]
		args = args[1:]
		if action != "commit" && action != "push" {
			if !slices.Contains([]string{"status", "diff", "log", "show", "rev-parse"}, action) {
				dirty = true
			}
			continue
		}
		if dirty || unsupported {
			return scanUnavailable
		}
		if action == "commit" {
			all := false
			for len(args) > 0 {
				a := args[0]
				args = args[1:]
				short := shortCommitOption.FindStringSubmatch(a)
				switch {
				case a == "-m" || a == "--message" || a == "-F" || a == "--file":
					if len(args) == 0 {
						return scanUnavailable
					}
					args = args[1:]
				case a == "--all":
					all = true
				case slices.Contains(strings.Fields("--allow-empty --signoff --quiet --verbose --no-edit --amend --no-verify --gpg-sign --no-gpg-sign"), a), strings.HasPrefix(a, "--message="), strings.HasPrefix(a, "--gpg-sign="):
				case a != "-" && short != nil:
					all = all || strings.Contains(short[1], "a")
					if (short[2] == "m" || short[2] == "F") && short[3] == "" {
						if len(args) == 0 {
							return scanUnavailable
						}
						args = args[1:]
					}
				default:
					return scanUnavailable
				}
			}
			if why := scanSecretCommit(ctx, where, all); why != "" {
				return why
			}
			dirty = true
		} else if why := scanSecretPush(ctx, where, args, scope); why != "" {
			return why
		}
	}
	return ""
}

func secretGit(ctx context.Context, cwd string, args ...string) (string, error) {
	return secretGitInput(ctx, cwd, "", args...)
}

func secretGitInput(ctx context.Context, cwd, input string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", cwd}, args...)...)
	cmd.Stdin = strings.NewReader(input)
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	return string(out), err // Never return subprocess stderr or an exception value.
}

func scanSecretPush(ctx context.Context, cwd string, args []string, scope AppScope) string {
	var positional []string
	tags, deleteRefs := false, false
	for _, a := range args {
		if a == "--delete" || a == "-d" {
			deleteRefs = true
			continue
		}
		if a == "--tags" {
			tags = true
			continue
		}
		if slices.Contains([]string{"-u", "--set-upstream", "-q", "--quiet", "--force", "-f", "--no-verify", "--force-with-lease", "--dry-run", "--porcelain"}, a) || strings.HasPrefix(a, "--force-with-lease=") {
			continue
		}
		if strings.HasPrefix(a, "-") {
			return scanUnavailable
		}
		positional = append(positional, a)
	}
	if deleteRefs && !scope.Enabled() {
		return ""
	}
	if len(positional) == 0 {
		branch, err := secretGit(ctx, cwd, "branch", "--show-current")
		if err != nil {
			return scanUnavailable
		}
		branchKey := "branch." + strings.TrimSpace(branch)
		remote := "origin"
		for _, key := range []string{branchKey + ".pushRemote", "remote.pushDefault", branchKey + ".remote"} {
			if value, err := secretGit(ctx, cwd, "config", "--get", key); err == nil && strings.TrimSpace(value) != "" {
				remote = strings.TrimSpace(value)
				break
			}
		}
		positional = []string{remote}
	}
	remote := positional[0]
	remotes, err := secretGit(ctx, cwd, "remote")
	if err != nil || !slices.Contains(strings.Fields(remotes), remote) {
		return scanUnavailable
	}
	if scope.Enabled() {
		urls, err := secretGit(ctx, cwd, "remote", "get-url", "--push", "--all", remote)
		if err != nil || strings.TrimSpace(urls) == "" {
			return "app scope: cannot determine the Git push destination"
		}
		if why := scope.Check(ctx, strings.Split(strings.TrimSpace(urls), "\n")...); why != "" {
			return why
		}
	}
	// Ref deletion still changes the target repository but adds no commit content.
	if deleteRefs {
		return ""
	}
	refs := positional[1:]
	if len(refs) == 0 && !tags {
		refs = []string{"HEAD"}
	}
	if tags {
		localTags, err := secretGit(ctx, cwd, "for-each-ref", "--format=%(refname)", "refs/tags/")
		if err != nil {
			return scanUnavailable
		}
		refs = append(refs, strings.Fields(localTags)...)
	}
	var sources []string
	for _, ref := range refs {
		source, _, _ := strings.Cut(strings.TrimPrefix(ref, "+"), ":")
		if source != "" {
			sources = append(sources, source+"^{}")
		}
	}
	if len(sources) == 0 {
		return ""
	}
	// Resolve every source once; annotated tags peel recursively. No per-tag process.
	types, err := secretGitInput(ctx, cwd, strings.Join(sources, "\n")+"\n", "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return scanUnavailable
	}
	var commits, objects []string
	for _, line := range strings.Split(strings.TrimSpace(types), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return scanUnavailable
		}
		switch fields[1] {
		case "commit":
			commits = append(commits, fields[0])
		case "blob", "tree":
			objects = append(objects, fields[0])
		default:
			return scanUnavailable
		}
	}
	if len(commits) > 0 {
		patch, err := secretGitInput(ctx, cwd, strings.Join(commits, "\n")+"\n", "log", "--stdin", "--format=", "-p", "--diff-merges=remerge", "--no-color", "--text", "--no-ext-diff", "--no-textconv", "--unified=0", "--find-renames", "--not", "--remotes="+remote)
		if err != nil {
			return scanUnavailable
		}
		if why := scanSecretPatch(patch); why != "" {
			return why
		}
	}
	if len(objects) > 0 {
		return scanSecretObjects(ctx, cwd, remote, objects)
	}
	return ""
}

func secretRule(line string) string {
	for _, value := range classicToken.FindAllString(line, -1) {
		var checksum uint64
		for _, c := range value[len(value)-6:] {
			checksum = checksum*62 + uint64(strings.IndexRune("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", c))
		}
		if checksum == uint64(crc32.ChecksumIEEE([]byte(value[4:len(value)-6]))) {
			return "github-token"
		}
	}
	if fineToken.MatchString(line) {
		return "github-fine-grained-token"
	}
	if privateKey.MatchString(line) {
		return "private-key"
	}
	return ""
}

type secretFinding struct {
	path string
	line int
	rule string
}

func scanSecretPatch(patches ...string) string {
	findings := secretFindings(patches[0])
	for _, patch := range patches[1:] {
		present := make(map[secretFinding]bool)
		for _, finding := range secretFindings(patch) {
			present[finding] = true
		}
		findings = slices.DeleteFunc(findings, func(f secretFinding) bool { return !present[f] })
	}
	if len(findings) == 0 {
		return ""
	}
	f := findings[0]
	for _, pattern := range []*regexp.Regexp{classicToken, fineToken, privateKey} {
		f.path = pattern.ReplaceAllString(f.path, "[REDACTED]")
	}
	return fmt.Sprintf("secret-guard: file=%q line=%d rule=%s", f.path, f.line, f.rule)
}

func secretFindings(patch string) []secretFinding {
	var findings []secretFinding
	path, number, inHunk := "unknown", 0, false
	for _, line := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHunk = false
		case !inHunk && strings.HasPrefix(line, "+++ "):
			path = strings.TrimPrefix(line[4:], "b/")
		case strings.HasPrefix(line, "@@ "):
			inHunk = true
			if m := addedLine.FindStringSubmatch(line); m != nil {
				number, _ = strconv.Atoi(m[1])
			}
		case strings.HasPrefix(line, "+"):
			if rule := secretRule(line[1:]); rule != "" {
				findings = append(findings, secretFinding{path, number, rule})
			}
			number++
		case strings.HasPrefix(line, " "):
			number++
		}
	}
	return findings
}

// MERGE_HEAD is local state, including all octopus parents. A merge introduces
// a finding only where that final index/worktree line is new against every parent.
func scanSecretCommit(ctx context.Context, cwd string, all bool) string {
	mergePath, err := secretGit(ctx, cwd, "rev-parse", "--git-path", "MERGE_HEAD")
	if err != nil {
		return scanUnavailable
	}
	path := strings.TrimSpace(mergePath)
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return scanUnavailable
	}
	parents := append([]string{"HEAD"}, strings.Fields(string(data))...)
	var patches []string
	for _, parent := range parents {
		args := []string{"diff", "--cached"}
		if all {
			args = []string{"diff", parent}
		} else if parent != "HEAD" || len(parents) > 1 {
			args = append(args, parent)
		}
		patch, err := secretGit(ctx, cwd, append(args, "--no-color", "--text", "--no-ext-diff", "--no-textconv", "--find-renames", "--unified=0", "--")...)
		if err != nil {
			return scanUnavailable
		}
		patches = append(patches, patch)
	}
	return scanSecretPatch(patches...)
}

// Non-commit tag roots publish whole objects. Exclude every object reachable
// from the named remote before scanning only new blob contents, in one batch.
func scanSecretObjects(ctx context.Context, cwd, remote string, roots []string) string {
	ids, err := secretGitInput(ctx, cwd, strings.Join(roots, "\n")+"\n", "rev-list", "--stdin", "--objects", "--no-object-names", "--not", "--remotes="+remote)
	if err != nil {
		return scanUnavailable
	}
	// Git may retain explicit non-commit roots even when reachable from a
	// negative commit. Subtract remote object reachability explicitly as well.
	known, err := secretGit(ctx, cwd, "rev-list", "--objects", "--no-object-names", "--remotes="+remote)
	if err != nil {
		return scanUnavailable
	}
	published := make(map[string]bool)
	for _, id := range strings.Fields(known) {
		published[id] = true
	}
	pending := strings.Fields(ids)
	pending = slices.DeleteFunc(pending, func(id string) bool { return published[id] })
	if len(pending) == 0 {
		return ""
	}
	ids = strings.Join(pending, "\n") + "\n"
	output, err := secretGitInput(ctx, cwd, ids, "cat-file", "--batch")
	if err != nil {
		return scanUnavailable
	}
	for output != "" {
		header, rest, ok := strings.Cut(output, "\n")
		fields := strings.Fields(header)
		if !ok || len(fields) != 3 {
			return scanUnavailable
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(rest) {
			return scanUnavailable
		}
		content := rest[:size]
		output = rest[size+1:]
		if fields[1] == "blob" {
			if why := scanSecretPatch("+++ tag-object\n@@ -0,0 +1 @@\n+" + strings.ReplaceAll(content, "\n", "\n+")); why != "" {
				return why
			}
		}
	}
	return ""
}
