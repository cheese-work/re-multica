package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/gitguard"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// Keep Git off the heartbeat path. A proof is available for the
// next beat, and expires even if the connection is lost.
func (d *Daemon) verifyCheckout(q protocol.CheckoutProbe) {
	defer d.checkoutBusy.Store(false)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	proof := checkoutProof(ctx, d.cfg.WorkspacesRoot, q)
	d.checkoutReady.Store(proof)
	if proof != nil {
		time.AfterFunc(20*time.Second, func() { d.checkoutReady.CompareAndSwap(proof, nil) })
	}
}
func (d *Daemon) takeCheckoutProof() *protocol.CheckoutProof { return d.checkoutReady.Load() }

func checkoutProof(ctx context.Context, root string, q protocol.CheckoutProbe) *protocol.CheckoutProof {
	if root == "" || q.URL == "" || q.Key == "" {
		return nil
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil
	}
	wd, err := filepath.EvalSymlinks(q.WorkDir)
	if err != nil {
		return nil
	}
	rel, err := filepath.Rel(base, wd)
	if err != nil || !filepath.IsLocal(rel) || filepath.Base(rel) != "workdir" || len(strings.Split(rel, string(filepath.Separator))) != 3 {
		return nil
	}
	state := inspectTaskWorkdir(ctx, filepath.Dir(wd))
	if !state.allCleanAndPushed() || len(state.checkouts) != 1 || len(state.others) != 0 {
		return nil
	}
	repo := state.checkouts[0].Path
	// Permit the runtime brief and managed metadata alongside the checkout.
	entries, err := os.ReadDir(wd)
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		name := entry.Name()
		if name != filepath.Base(repo) && !strings.HasPrefix(name, ".") && name != "AGENTS.md" && name != "CLAUDE.md" {
			return nil
		}
	}
	read := func(args ...string) string {
		value, err := runGitGCReadOnlyCommandContext(ctx, repo, args...)
		if err != nil {
			return ""
		}
		return value
	}
	if strings.TrimSuffix(read("remote", "get-url", "origin"), ".git") != strings.TrimSuffix(q.URL, ".git") {
		return nil
	}
	branch := read("symbolic-ref", "--quiet", "--short", "HEAD")
	head := read("rev-parse", "--verify", "HEAD^{commit}")
	if branch == "" || head == "" || head != read("rev-parse", "--verify", "refs/remotes/origin/"+branch+"^{commit}") {
		return nil
	}
	// Remote-tracking refs can be stale after branch deletion or a force push.
	ref := "refs/heads/" + branch
	// This probe has no task credentials. Private repos require a matching
	// GitHub snapshot on the server. Never use the host's personal login.
	env := []string{"PATH=" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ALLOW_PROTOCOL=http:https"}
	cmd, finish, err := gitguard.Command(repo, gitguard.Options{Env: env}, "-c", "credential.helper=", "ls-remote", "--exit-code", "--refs", "--", q.URL, ref)
	if err != nil {
		return nil
	}
	out, err := runGitGCProcess(ctx, cmd, gitCmdTimeout)
	if finish() != nil || (err == nil && out != head+"\t"+ref) {
		return nil
	}
	return &protocol.CheckoutProof{Key: q.Key, Branch: branch, SHA: head, RemoteVerified: err == nil}
}
