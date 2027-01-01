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

const checkoutProofHold = 30 * time.Second
const checkoutProofTTL = 35 * time.Second

type checkoutObservation struct {
	protocol.CheckoutProgress
	since time.Time
}

// A busy runtime cannot suppress another runtime's heartbeat request.
func (d *Daemon) verifyCheckout(runtime string, q protocol.CheckoutProbe) {
	defer d.checkoutBusy.Delete(runtime)
	previous, _ := d.checkoutReady.Load(runtime)
	current, _ := previous.(*checkoutObservation)
	sameTask := current != nil && current.After == q.TaskID
	// Give each new proof a full sweep to be observed. Recheck the same
	// checkout on every probe so its proof stays fresh or is revoked.
	if current != nil && current.Proof != nil && !sameTask && time.Since(current.since) < checkoutProofHold {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	proof := checkoutProof(ctx, d.cfg.WorkspacesRoot, q)
	if proof == nil && current != nil && current.Proof != nil && !sameTask {
		// A failed probe for a different checkout must not erase a proof
		// that is still being reported. Its expiry will advance the cursor.
		return
	}
	since := time.Now()
	if sameTask && current.Proof != nil && proof != nil && current.Proof.Key == proof.Key {
		since = current.since
	}
	result := &checkoutObservation{
		CheckoutProgress: protocol.CheckoutProgress{After: q.TaskID, Proof: proof},
		since:            since,
	}
	d.checkoutReady.Store(runtime, result)
	time.AfterFunc(checkoutProofTTL, func() {
		cursor := &checkoutObservation{CheckoutProgress: protocol.CheckoutProgress{After: q.TaskID}}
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
		out[k.(string)] = v.(*checkoutObservation).CheckoutProgress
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
