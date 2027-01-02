package daemon

import (
	"context"
	"encoding/hex"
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

func (probe gcOriginProbe) git(ctx context.Context, input string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", probe.dir, "-c", "protocol.allow=never",
		"-c", "protocol.http.allow=always", "-c", "protocol.https.allow=always",
		"-c", "protocol.ssh.allow=always", "-c", "protocol.git.allow=always",
		"--config-env=remote.origin.url=MULTICA_GC_ORIGIN_URL"}, args...)...)
	cmd.Env = append(gitguard.HardenedEnv(os.Environ()), gitReadOnlyEnv...)
	cmd.Env = append(cmd.Env, "MULTICA_GC_ORIGIN_URL="+probe.url, "GIT_CEILING_DIRECTORIES="+filepath.Dir(probe.dir))
	cmd.Stdin = strings.NewReader(input)
	return runGitGCProcess(ctx, cmd, gitCmdTimeout)
}

func (probe gcOriginProbe) liveCommitTips(ctx context.Context, hashLen int) ([]string, error) {
	out, err := probe.git(ctx, "", "ls-remote", "--", "origin", "refs/heads/*", "refs/tags/*", "refs/pull/*/head")
	if err != nil {
		return nil, err
	}
	var advertised []string
	for _, line := range strings.Split(out, "\n") {
		oid, _, ok := strings.Cut(line, "\t")
		if !ok || len(oid) != hashLen {
			continue
		}
		if _, err := hex.DecodeString(oid); err == nil {
			advertised = append(advertised, oid)
		}
	}
	return advertised, nil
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

// Fetch by advertised object ID into a disposable repository. The checkout's
// objects can speed up negotiation, but no tracking refs, objects, or FETCH_HEAD
// in the checkout or shared cache are updated, including during a dry run.
func (probe gcOriginProbe) fetchMissing(ctx context.Context, repo gitguard.Repo, hashLen int, missing []string) bool {
	shallow, err := runGitGCReadOnlyCommandContext(ctx, repo.WorkTree, "rev-parse", "--is-shallow-repository")
	if err != nil || shallow != "false" || strings.ContainsAny(repo.CommonDir, "\r\n") {
		// The disposable repository does not share the checkout's shallow boundary.
		return false
	}
	format := "sha1"
	if hashLen == 64 {
		format = "sha256"
	}
	if _, err := probe.git(ctx, "", "init", "--bare", "--template=", "--object-format="+format); err != nil {
		return false
	}
	if err := os.WriteFile(filepath.Join(probe.dir, "objects", "info", "alternates"), []byte(filepath.Join(repo.CommonDir, "objects")+"\n"), 0o600); err != nil {
		return false
	}
	_, err = probe.git(ctx, strings.Join(missing, "\n")+"\n",
		"fetch", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", "--stdin", "origin")
	return err == nil
}
