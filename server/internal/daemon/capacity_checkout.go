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

// A busy runtime cannot suppress another runtime's heartbeat request.
func (d *Daemon) verifyCheckout(runtime string, q protocol.CheckoutProbe) {
	defer d.checkoutBusy.Delete(runtime)
	// Keep reporting the proof for its full observation window. Once it
	// expires, the cursor alone lets the server request the next checkout.
	if current, ok := d.checkoutReady.Load(runtime); ok && current.(*protocol.CheckoutProgress).Proof != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := &protocol.CheckoutProgress{After: q.TaskID, Proof: checkoutProof(ctx, d.cfg.WorkspacesRoot, q)}
	d.checkoutReady.Store(runtime, result)
	time.AfterFunc(20*time.Second, func() {
		cursor := &protocol.CheckoutProgress{After: q.TaskID}
		if d.checkoutReady.CompareAndSwap(runtime, result, cursor) {
			time.AfterFunc(time.Minute, func() { d.checkoutReady.CompareAndDelete(runtime, cursor) })
		}
	})
}

func (d *Daemon) checkoutReports() *protocol.CheckoutReports {
	var out protocol.CheckoutReports
	d.checkoutReady.Range(func(k, v any) bool {
		if out == nil {
			out = make(protocol.CheckoutReports)
		}
		out[k.(string)] = *v.(*protocol.CheckoutProgress)
		return true
	})
	if out == nil {
		return nil
	}
	return &out
}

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
	// Stash entries are shared and cannot reliably be attributed to a worktree.
	stash, err := runGitGCReadOnlyCommandContext(ctx, repo, "for-each-ref", "--format=%(objectname)", "refs/stash")
	if err != nil || stash != "" {
		return nil
	}
	// HEAD's reflog follows this worktree through branch switches and detached
	// commits. Shared branch refs and other worktrees can contain unrelated work.
	reflog, err := runGitGCReadOnlyCommandContext(ctx, repo, "log", "-g", "--format=%H", "--no-show-signature", "HEAD", "--")
	if err != nil || reflog == "" {
		return nil
	}
	local, err := runGitGCReadOnlyInput(ctx, repo, "HEAD\n"+reflog+"\n", "rev-list", "--count", "--stdin", "--not", "--remotes=origin")
	if err != nil || local != "0" {
		return nil
	}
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
