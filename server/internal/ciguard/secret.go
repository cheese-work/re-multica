package ciguard

import (
	"context"
	"fmt"
	"hash/crc32"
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
var addedLine = regexp.MustCompile(`\+(\d+)`)

// CheckSecrets scans literal git commit/push additions, never credentials or
// the network. Like the command guard, this is not a shell sandbox: aliases,
// generated scripts and runtime expansions require repository push protection.
// The complete scan has a budget shorter than the managed Codex hook timeout.
func CheckSecrets(command, cwd string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	return checkSecrets(ctx, command, cwd, false)
}

const scanUnavailable = "secret-guard: scan unavailable; split commands and verify local remote refs"

func checkSecrets(ctx context.Context, command, cwd string, dirty bool) string {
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
			if filepath.IsAbs(words[1]) {
				cwd = words[1]
			} else {
				cwd = filepath.Join(cwd, words[1])
			}
			continue
		}
		if shells[filepath.Base(words[0])] && slices.Contains(words, "-c") {
			i := slices.Index(words, "-c")
			if i+1 < len(words) {
				if why := checkSecrets(ctx, words[i+1], cwd, dirty); why != "" {
					return why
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
				if filepath.IsAbs(args[0]) {
					where = args[0]
				} else {
					where = filepath.Join(where, args[0])
				}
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
			for len(args) > 0 {
				a := args[0]
				args = args[1:]
				switch {
				case a == "-m" || a == "--message" || a == "-F" || a == "--file":
					if len(args) == 0 {
						return scanUnavailable
					}
					args = args[1:]
				case slices.Contains([]string{"--allow-empty", "--signoff", "--quiet", "--verbose"}, a), strings.HasPrefix(a, "--message="):
				case regexp.MustCompile(`^-[qsv]+$`).MatchString(a):
				case regexp.MustCompile(`^-[qsv]*[mF]`).MatchString(a):
					if strings.HasSuffix(a, "m") || strings.HasSuffix(a, "F") {
						if len(args) == 0 {
							return scanUnavailable
						}
						args = args[1:]
					}
				default:
					return scanUnavailable
				}
			}
			patch, err := secretGit(ctx, where, "diff", "--cached", "--no-color", "--text", "--no-ext-diff", "--no-textconv", "--unified=0", "--")
			if err != nil {
				return scanUnavailable
			}
			if why := scanSecretPatch(patch); why != "" {
				return why
			}
			dirty = true
		} else if why := scanSecretPush(ctx, where, args); why != "" {
			return why
		}
	}
	return ""
}

func secretGit(ctx context.Context, cwd string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", cwd}, args...)...)
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	return string(out), err // Never return subprocess stderr or an exception value.
}

func scanSecretPush(ctx context.Context, cwd string, args []string) string {
	var positional []string
	for _, a := range args {
		if slices.Contains([]string{"-u", "--set-upstream", "-q", "--quiet", "--force", "--force-with-lease", "--dry-run", "--porcelain"}, a) {
			continue
		}
		if strings.HasPrefix(a, "-") {
			return scanUnavailable
		}
		positional = append(positional, a)
	}
	if len(positional) == 0 {
		branch, err := secretGit(ctx, cwd, "branch", "--show-current")
		if err != nil {
			return scanUnavailable
		}
		remote, err := secretGit(ctx, cwd, "config", "--get", "branch."+strings.TrimSpace(branch)+".remote")
		if err != nil {
			return scanUnavailable
		}
		positional = []string{strings.TrimSpace(remote)}
	}
	remote := positional[0]
	remotes, err := secretGit(ctx, cwd, "remote")
	if err != nil || !slices.Contains(strings.Fields(remotes), remote) {
		return scanUnavailable
	}
	refs := positional[1:]
	if len(refs) == 0 {
		refs = []string{"HEAD"}
	}
	for _, ref := range refs {
		source, _, _ := strings.Cut(strings.TrimPrefix(ref, "+"), ":")
		if source == "" {
			continue
		}
		tip, err := secretGit(ctx, cwd, "rev-parse", "--verify", source+"^{commit}")
		if err != nil {
			return scanUnavailable
		}
		commits, err := secretGit(ctx, cwd, "rev-list", strings.TrimSpace(tip), "--not", "--remotes="+remote)
		if err != nil {
			return scanUnavailable
		}
		for _, commit := range strings.Fields(commits) {
			patch, err := secretGit(ctx, cwd, "show", "--format=", "--diff-merges=remerge", "--no-color", "--text", "--no-ext-diff", "--no-textconv", "--unified=0", commit, "--")
			if err != nil {
				return scanUnavailable
			}
			if why := scanSecretPatch(patch); why != "" {
				return why
			}
		}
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

func scanSecretPatch(patch string) string {
	path, number := "unknown", 0
	for _, line := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "+++ "):
			path = strings.TrimPrefix(line[4:], "b/")
		case strings.HasPrefix(line, "@@ "):
			if m := addedLine.FindStringSubmatch(line); m != nil {
				number, _ = strconv.Atoi(m[1])
			}
		case strings.HasPrefix(line, "+"):
			if rule := secretRule(line[1:]); rule != "" {
				for _, p := range []*regexp.Regexp{classicToken, fineToken, privateKey} {
					path = p.ReplaceAllString(path, "[REDACTED]")
				}
				return fmt.Sprintf("secret-guard: file=%q line=%d rule=%s", path, number, rule)
			}
			number++
		case strings.HasPrefix(line, " "):
			number++
		}
	}
	return ""
}
