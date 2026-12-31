package gitguard

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

type entry struct {
	key, value string
	bare       bool // `[a] b` with no value, which means true
}

// listConfig parses a private copy of a configuration file. With --file, Git
// neither follows includes nor starts anything the file names.
func listConfig(path string) ([]entry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if cached, ok := parsed.Load(sum); ok {
		return cached.([]entry), nil
	}
	cmd := exec.Command("git", "config", "--file", path, "--null", "--list")
	cmd.Dir = filepath.Dir(path)
	cmd.Env = HardenedEnv(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("parse git config: %w", err)
	}
	var entries []entry
	for _, record := range strings.Split(string(out), "\x00") {
		if record == "" {
			continue
		}
		key, value, found := strings.Cut(record, "\n")
		entries = append(entries, entry{key: key, value: value, bare: !found})
	}
	// ponytail: dropped whole when full; an LRU if one host ever has more
	// distinct configurations than this.
	if parsedCount.Add(1) > 512 {
		parsed.Clear()
		parsedCount.Store(1)
	}
	parsed.Store(sum, entries)
	return entries, nil
}

// parsed remembers listConfig by content: one checkout runs many commands
// against the same few files.
var (
	parsed      sync.Map // [sha256.Size]byte -> []entry, never modified
	parsedCount atomic.Int64
)

// plainKeys are the settings a run may choose for the daemon's Git. It is an
// allow list because any other key, known or added by a later Git, may name a
// program or a file: nothing here is a command, an include, or a write target.
var plainKeys = map[string]bool{
	"core.repositoryformatversion": true,
	"core.filemode":                true,
	"core.symlinks":                true,
	"core.ignorecase":              true,
	"core.precomposeunicode":       true,
	"core.logallrefupdates":        true,
	"core.autocrlf":                true,
	"core.eol":                     true,
	"core.safecrlf":                true,
	"core.longpaths":               true,
	"core.quotepath":               true,
	"core.sparsecheckout":          true,
	"core.sparsecheckoutcone":      true,
	"index.sparse":                 true,
	"user.name":                    true,
	"user.email":                   true,
	"author.name":                  true,
	"author.email":                 true,
	"committer.name":               true,
	"committer.email":              true,
	"commit.gpgsign":               true,
	"tag.gpgsign":                  true,
	"http.sslcainfo":               true,
	"multica.checkout-mode":        true,
}

var remoteKeys = map[string]bool{
	"url": true, "pushurl": true, "fetch": true, "tagopt": true,
	"promisor": true, "partialclonefilter": true,
}

// allowed reports whether a setting from a run-writable file reaches Git. Keys
// arrive lower-cased except for the part between the first and last dot.
func allowed(e entry, common bool) bool {
	key := e.key
	if plainKeys[key] {
		return true
	}
	section, name := key[:strings.Index(key, ".")+1], key[strings.LastIndex(key, ".")+1:]
	switch section {
	case "extensions.":
		// Without worktreeConfig Git does not read config.worktree at all, and
		// a refStorage URI could move the refs elsewhere.
		switch name {
		case "objectformat", "compatobjectformat", "partialclone", "preciousobjects", "relativeworktrees", "noop":
			return true
		}
		return name == "refstorage" && (e.value == "files" || e.value == "reftable")
	case "remote.":
		return remoteKeys[name]
	case "branch.":
		return name == "remote" || name == "merge"
	case "core.":
		return common && name == "excludesfile"
	}
	return false
}

func quote(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\b", `\b`).Replace(value) + `"`
}

func render(b *strings.Builder, entries []entry) {
	for _, e := range entries {
		first, last := strings.Index(e.key, "."), strings.LastIndex(e.key, ".")
		b.WriteString("[" + e.key[:first])
		if first != last {
			b.WriteString(` "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(e.key[first+1:last]) + `"`)
		}
		b.WriteString("]\n\t" + e.key[last+1:])
		if !e.bare {
			b.WriteString(" = " + quote(e.value))
		}
		b.WriteString("\n")
	}
}

// shadow is the private common directory of one Git command.
type shadow struct {
	repo    Repo
	private string // the checkout's own configuration file in GitDir
	dir     string // links plus config; what Git sees
	scratch string // parent of dir, for private copies
	written string // config as Git received it
}

func newShadow(repo Repo, trustedCommon bool, knownRemote func(string) bool) (_ *shadow, err error) {
	// The sandbox gives runs their own temporary directory, so this one is
	// out of their reach.
	scratch, err := os.MkdirTemp("", "multica-gitguard-*")
	if err != nil {
		return nil, err
	}
	s := &shadow{repo: repo, scratch: scratch, dir: filepath.Join(scratch, "common")}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(scratch)
		}
	}()
	if err := os.Mkdir(s.dir, 0o700); err != nil {
		return nil, err
	}
	// Git creates logs/ on demand, which must not happen in here.
	if err := os.Mkdir(filepath.Join(repo.CommonDir, "logs"), 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	for _, name := range linkedNames {
		if name == "HEAD" && !repo.Linked {
			continue // Git writes this one, and finds it in GIT_DIR
		}
		target := filepath.Join(repo.CommonDir, name)
		// packed-refs and shallow are files Git may create through the link.
		if _, err := os.Lstat(target); err != nil && name != "packed-refs" && name != "shallow" {
			continue
		}
		if err := os.Symlink(target, filepath.Join(s.dir, name)); err != nil {
			return nil, err
		}
	}

	var entries []entry
	common, err := s.read(filepath.Join(repo.CommonDir, "config"))
	if err != nil {
		return nil, err
	}
	fromRun := func(e entry, shared bool) bool {
		if strings.HasPrefix(e.key, "remote.") && (strings.HasSuffix(e.key, ".url") || strings.HasSuffix(e.key, ".pushurl")) &&
			!networkURL(e.value) && (knownRemote == nil || !knownRemote(e.value)) {
			return false
		}
		return allowed(e, shared)
	}
	isFormat := func(e entry) bool {
		return e.key == "core.repositoryformatversion" || strings.HasPrefix(e.key, "extensions.")
	}
	if trustedCommon {
		// Git reads the format from this file only, not through the include.
		entries = filter(common, func(e entry) bool { return isFormat(e) && allowed(e, true) })
		entries = append(entries, entry{key: "include.path", value: filepath.Join(repo.CommonDir, "config")})
	} else {
		entries = filter(common, func(e entry) bool { return fromRun(e, repo.Linked) })
	}
	s.private = "config"
	if slices.ContainsFunc(common, func(e entry) bool {
		return e.key == "extensions.worktreeconfig" && (e.bare || truthy(e.value))
	}) {
		s.private = "config.worktree"
		own, err := s.read(filepath.Join(repo.GitDir, s.private))
		if err != nil {
			return nil, err
		}
		entries = append(entries, filter(own, func(e entry) bool { return !isFormat(e) && fromRun(e, false) })...)
	}
	entries = append(entries, entry{key: "core.bare", value: "false"})
	var b strings.Builder
	render(&b, lastValues(entries))
	s.written = b.String()
	return s, os.WriteFile(filepath.Join(s.dir, "config"), []byte(s.written), 0o600)
}

// NetworkRemoteURL reads a network URL without loading checkout configuration
// into a Git transport process. A private snapshot works on every platform.
func (r Repo) NetworkRemoteURL(name string) (string, error) {
	scratch, err := os.MkdirTemp("", "multica-gitguard-config-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(scratch)
	reader := shadow{scratch: scratch}
	entries, err := reader.read(filepath.Join(r.CommonDir, "config"))
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(entries, func(e entry) bool {
		return e.key == "extensions.worktreeconfig" && (e.bare || truthy(e.value))
	}) {
		own, err := reader.read(filepath.Join(r.GitDir, "config.worktree"))
		if err != nil {
			return "", err
		}
		entries = append(slices.Clone(entries), own...)
	}
	for _, e := range entries {
		if e.key != "remote."+name+".url" {
			continue
		}
		if !networkURL(e.value) || strings.ContainsAny(e.value, "\r\n") {
			return "", refuse("remote %s is not a network URL", name)
		}
		return e.value, nil
	}
	return "", refuse("remote %s has no URL", name)
}

func truthy(value string) bool {
	switch strings.ToLower(value) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

// networkURL reports whether Git reaches url over the network. Everything else
// is a path or a transport helper, both of which start a local program.
func networkURL(url string) bool {
	if strings.Contains(url, "::") {
		return false
	}
	if scheme, _, ok := strings.Cut(url, "://"); ok {
		switch scheme {
		case "https", "http", "ssh", "git", "git+ssh", "ssh+git":
			return true
		}
		return false
	}
	// host:path, unless a slash comes first or it is a Windows drive.
	host, _, ok := strings.Cut(url, ":")
	return ok && len(host) > 1 && !strings.Contains(host, "/")
}

// lastValues keeps the effective value of the plain settings. They come from two
// files, and `git config key value` refuses a key with several values in one.
func lastValues(entries []entry) []entry {
	last := map[string]int{}
	for i, e := range entries {
		last[e.key] = i
	}
	var out []entry
	for i, e := range entries {
		if !plainKeys[e.key] || last[e.key] == i {
			out = append(out, e)
		}
	}
	return out
}

func filter(entries []entry, keep func(entry) bool) []entry {
	var out []entry
	for _, e := range entries {
		if keep(e) {
			out = append(out, e)
		}
	}
	return out
}

// read parses a snapshot of a configuration file; a missing one is empty.
func (s *shadow) read(path string) ([]entry, error) {
	data, err := readRegular(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(data) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.parse(data)
}

func (s *shadow) parse(data []byte) ([]entry, error) {
	path := filepath.Join(s.scratch, "snapshot")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return nil, err
	}
	return listConfig(path)
}

// finish carries the settings Git itself changed (a new branch's upstream, a
// remote URL) over to the real files, leaving everything else in them alone.
func (s *shadow) finish() error {
	defer os.RemoveAll(s.scratch)
	data, err := os.ReadFile(filepath.Join(s.dir, "config"))
	if err != nil || string(data) == s.written {
		return err
	}
	before, err := s.parse([]byte(s.written))
	if err != nil {
		return err
	}
	after, err := s.parse(data)
	if err != nil {
		return err
	}
	var shared, private []change
	for _, c := range changedKeys(before, after) {
		switch {
		case c.key == "extensions.worktreeconfig":
			// sparse-checkout turns it on when it is missing, as it is here.
		case strings.HasPrefix(c.key, "branch.") || strings.HasPrefix(c.key, "remote."):
			shared = append(shared, c)
		default:
			private = append(private, c)
		}
	}
	openShared := s.repo.openGitDir
	if s.repo.Linked {
		openShared = func() (*os.Root, error) { return os.OpenRoot(s.repo.CommonDir) }
	}
	openPrivate := s.repo.openGitDir
	if s.private == "config" {
		openPrivate = openShared
	}
	return errors.Join(
		s.store(openShared, "config", shared),
		s.store(openPrivate, s.private, private),
	)
}

type change struct {
	key    string
	values []entry // empty: the key was removed
}

func changedKeys(before, after []entry) []change {
	var changes []change
	seen := map[string]bool{}
	for _, e := range append(slices.Clone(before), after...) {
		if seen[e.key] {
			continue
		}
		seen[e.key] = true
		same := func(other entry) bool { return other.key == e.key }
		if now := filter(after, same); !slices.Equal(filter(before, same), now) {
			changes = append(changes, change{e.key, now})
		}
	}
	return changes
}

func (s *shadow) store(open func() (*os.Root, error), name string, changes []change) error {
	if len(changes) == 0 {
		return nil
	}
	root, err := open()
	if err != nil {
		return err
	}
	defer root.Close()
	return editConfig(root, name, func(contents []byte) ([]byte, error) {
		path := filepath.Join(s.scratch, "edit")
		if err := os.WriteFile(path, contents, 0o600); err != nil {
			return nil, err
		}
		run := func(args ...string) error {
			cmd := exec.Command("git", append([]string{"config", "--file", path}, args...)...)
			cmd.Dir = s.scratch
			cmd.Env = HardenedEnv(os.Environ())
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("store git config: %s: %w", strings.TrimSpace(string(out)), err)
			}
			return nil
		}
		for _, c := range changes {
			var exitErr *exec.ExitError
			if err := run("--unset-all", c.key); err != nil && !(errors.As(err, &exitErr) && exitErr.ExitCode() == 5) {
				return nil, err // 5: the key was not set
			}
			for _, v := range c.values {
				value := v.value
				if v.bare {
					value = "true"
				}
				if err := run("--add", c.key, value); err != nil {
					return nil, err
				}
			}
		}
		return os.ReadFile(path)
	})
}
