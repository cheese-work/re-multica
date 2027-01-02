package daemon

import (
	"context"
	"encoding/hex"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/gitguard"
)

type gcOriginProbe struct {
	dir string
	url string
}

type gcOriginPassKey struct{}

type gcOriginKey struct {
	url     string
	hashLen int
}

type gcOriginPass struct {
	origins  map[gcOriginKey]*gcOriginSnapshot
	outcomes map[string]string // empty for completed proofs (including unpublished history)
	logger   *slog.Logger
	daemon   *Daemon
}

type gcOriginSnapshot struct {
	gcOriginProbe
	refs         map[string]string
	advertised   []string
	failure      string
	fetchFailure string
	fetched      bool
}

func newGCOriginPass(d *Daemon) *gcOriginPass {
	pass := &gcOriginPass{
		origins:  make(map[gcOriginKey]*gcOriginSnapshot),
		outcomes: make(map[string]string),
		daemon:   d,
	}
	if d != nil {
		pass.logger = d.logger
	}
	return pass
}

func (pass *gcOriginPass) close() {
	for _, snapshot := range pass.origins {
		if snapshot.dir != "" {
			_ = os.RemoveAll(snapshot.dir)
		}
	}
}

func (pass *gcOriginPass) record(path string, state checkoutGitState, reason string) checkoutGitState {
	pass.outcomes[path] = ""
	if state == checkoutStateUnknown {
		pass.outcomes[path] = reason
	}
	if reason != "" && pass.logger != nil {
		pass.logger.Debug("gc: checkout history retained", "path", path, "reason", reason)
	}
	return state
}

func (pass *gcOriginPass) warn() {
	if pass.logger == nil {
		return
	}
	failures := map[string]int{}
	total := 0
	for _, reason := range pass.outcomes {
		if reason != "" {
			failures[reason]++
			total++
		}
	}
	if total > len(pass.outcomes)/2 {
		pass.logger.Warn("gc: checkout history proof failed for most checkouts", "failed", total,
			"checked", len(pass.outcomes), "reasons", failures)
	}
}

func (pass *gcOriginPass) snapshot(ctx context.Context, url string, hashLen int) *gcOriginSnapshot {
	key := gcOriginKey{url, hashLen}
	if snapshot := pass.origins[key]; snapshot != nil {
		return snapshot
	}
	snapshot := &gcOriginSnapshot{}
	pass.origins[key] = snapshot
	scratch, err := os.MkdirTemp("", "multica-gc-origin-")
	if err != nil {
		snapshot.failure = "scratch unavailable"
		return snapshot
	}
	snapshot.gcOriginProbe = gcOriginProbe{dir: scratch, url: url}
	snapshot.refs, snapshot.advertised, err = snapshot.liveCommitTips(ctx, hashLen)
	if err != nil || len(snapshot.advertised) == 0 {
		snapshot.failure = "origin unavailable or empty"
	}
	return snapshot
}

func (probe gcOriginProbe) git(ctx context.Context, input string, args ...string) (string, error) {
	return probe.run(ctx, "", input, args...)
}

func (probe gcOriginProbe) run(ctx context.Context, alternate, input string, args ...string) (string, error) {
	gitArgs := []string{"-C", probe.dir, "-c", "protocol.allow=never",
		"-c", "protocol.http.allow=always", "-c", "protocol.https.allow=always",
		"-c", "protocol.ssh.allow=always", "-c", "protocol.git.allow=always",
		"--config-env=remote.origin.url=MULTICA_GC_ORIGIN_URL"}
	if alternate != "" {
		gitArgs = append(gitArgs, "-c", "remote.origin.promisor=false")
	}
	cmd := exec.Command("git", append(gitArgs, args...)...)
	cmd.Env = append(gitguard.HardenedEnv(os.Environ()), gitReadOnlyEnv...)
	cmd.Env = append(cmd.Env, "MULTICA_GC_ORIGIN_URL="+probe.url, "GIT_CEILING_DIRECTORIES="+filepath.Dir(probe.dir))
	if alternate != "" {
		// Git accepts C-style quoted alternate paths, including list separators.
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(alternate)
		cmd.Env = append(cmd.Env, `GIT_ALTERNATE_OBJECT_DIRECTORIES="`+escaped+`"`)
	}
	cmd.Stdin = strings.NewReader(input)
	return runGitGCProcess(ctx, cmd, gitCmdTimeout)
}

func (probe gcOriginProbe) liveCommitTips(ctx context.Context, hashLen int) (map[string]string, []string, error) {
	out, err := probe.git(ctx, "", "ls-remote", "--", "origin", "refs/heads/*", "refs/tags/*", "refs/pull/*/head")
	if err != nil {
		return nil, nil, err
	}
	refs := make(map[string]string)
	var advertised []string
	for _, line := range strings.Split(out, "\n") {
		oid, ref, ok := strings.Cut(line, "\t")
		if !ok || len(oid) != hashLen {
			continue
		}
		if _, err := hex.DecodeString(oid); err == nil {
			refs[ref] = oid
			advertised = append(advertised, oid)
		}
	}
	return refs, advertised, nil
}

func splitOriginCommitTips(run func(string, ...string) (string, error), advertised []string) (known, missing []string, err error) {
	if len(advertised) == 0 {
		return nil, nil, nil
	}
	objects, err := run(strings.Join(advertised, "\n")+"\n", "--no-replace-objects",
		"cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return nil, nil, err
	}
	for _, line := range strings.Split(objects, "\n") {
		oid, kind, _ := strings.Cut(line, " ")
		switch kind {
		case "commit":
			known = append(known, oid)
		case "missing":
			missing = append(missing, oid)
		}
	}
	return known, missing, nil
}

// Fetch the advertised snapshot once, independently of any checkout. In
// particular, negotiation must not advertise blobs a partial clone lacks.
func (snapshot *gcOriginSnapshot) fetch(ctx context.Context, hashLen int) bool {
	if snapshot.fetchFailure != "" {
		return false
	}
	if snapshot.fetched {
		return true
	}
	format := "sha1"
	if hashLen == 64 {
		format = "sha256"
	}
	if _, err := snapshot.git(ctx, "", "init", "--bare", "--template=", "--object-format="+format); err != nil {
		snapshot.fetchFailure = "scratch init failed"
		return false
	}
	_, err := snapshot.git(ctx, strings.Join(snapshot.advertised, "\n")+"\n",
		"fetch", "--filter=tree:0", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", "--stdin", "origin")
	if err != nil {
		snapshot.fetchFailure = "origin fetch failed"
		return false
	}
	snapshot.fetched = true
	return true
}

// Only use the same workspace's daemon-owned cache, and only while it is
// attached. A detached cache can itself be reclaimed in this cleaning pass.
func (pass *gcOriginPass) cacheRefs(ctx context.Context, checkout, url string) map[string]string {
	d := pass.daemon
	if d == nil || d.repoCache == nil {
		return nil
	}
	relative, err := filepath.Rel(d.cfg.WorkspacesRoot, checkout)
	if err != nil {
		return nil
	}
	workspace, _, ok := strings.Cut(relative, string(filepath.Separator))
	if !ok || strings.HasPrefix(workspace, ".") {
		return nil
	}
	bare := d.repoCache.Lookup(workspace, url)
	if bare == "" || !d.repoBarePathIsLive(bare) {
		return nil
	}
	out, err := runGitGCBareReadOnlyCommandContext(ctx, bare, "--no-replace-objects",
		"for-each-ref", "--format=%(refname) %(objectname) %(objecttype)", "refs/tags", "refs/remotes/origin")
	if err != nil {
		return nil
	}
	refs := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && (fields[2] == "tag" || fields[2] == "commit") {
			refs[fields[0]] = fields[1]
		}
	}
	return refs
}
