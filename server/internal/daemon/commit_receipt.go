package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/repocache"
)

type commitReceiptCheckout struct {
	url, initialSHA string
}

var receiptSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (d *Daemon) registerCommitReceiptCheckout(ctx context.Context, token, path, url string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	sha, err := runGitGCReadOnlyCommandContext(ctx, resolved, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return err
	}
	if err := repocache.InstallCommitReceiptHooks(resolved); err != nil {
		return err
	}
	d.repoCheckoutTasksMu.Lock()
	defer d.repoCheckoutTasksMu.Unlock()
	task, ok := d.repoCheckoutTasks[token]
	if ok {
		if _, registered := task.commitCheckouts[resolved]; !registered {
			task.commitCheckouts[resolved] = commitReceiptCheckout{url: url, initialSHA: strings.TrimSpace(sha)}
		}
	}
	return nil
}

func (d *Daemon) commitReceiptHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	task, auth := d.activeRepoCheckoutTask(r)
	if auth != repoCheckoutAuthOK {
		d.writeRepoCheckoutAuthError(w, auth)
		return
	}
	var req struct {
		Path string `json:"path"`
		SHA  string `json:"sha"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req) != nil || !filepath.IsAbs(req.Path) || !receiptSHA.MatchString(req.SHA) {
		http.Error(w, "invalid commit checkout path", http.StatusBadRequest)
		return
	}
	checkoutPath := filepath.Clean(req.Path)
	d.repoCheckoutTasksMu.RLock()
	checkout, registered := task.commitCheckouts[checkoutPath]
	d.repoCheckoutTasksMu.RUnlock()
	if !registered {
		// Shared cache hooks can also run in unmanaged or older worktrees.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	sha, err := newNeutralCommitSHA(ctx, checkoutPath, checkout.initialSHA)
	if err != nil {
		http.Error(w, "could not inspect managed commit", http.StatusBadGateway)
		return
	}
	if sha != req.SHA {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if d.client == nil {
		http.Error(w, "daemon client unavailable", http.StatusServiceUnavailable)
		return
	}
	path := fmt.Sprintf("/api/daemon/workspaces/%s/github/commit-receipts", task.WorkspaceID)
	body := map[string]string{"repo_url": checkout.url, "sha": sha, "task_id": task.TaskID}
	if err := d.client.postJSONWithRetry(ctx, path, body, nil, []time.Duration{200 * time.Millisecond}); err != nil {
		d.logger.Warn("could not store commit receipt", "task_id", task.TaskID, "sha", sha, "error", err)
		http.Error(w, "could not store commit receipt", http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func newNeutralCommitSHA(ctx context.Context, path, initialSHA string) (string, error) {
	head, err := runGitGCReadOnlyCommandContext(ctx, path, "reflog", "-1", "--format=%H%x00%gs", "HEAD")
	if err != nil {
		return "", err
	}
	sha, action, _ := strings.Cut(strings.TrimSpace(head), "\x00")
	if !receiptSHA.MatchString(sha) || sha == initialSHA {
		return "", nil
	}
	if strings.HasPrefix(action, "merge ") {
		// A fast-forward also runs post-merge, but has no new author.
		if strings.Contains(action, ": Fast-forward") {
			return "", nil
		}
	} else if !strings.HasPrefix(action, "commit:") && !strings.HasPrefix(action, "commit (") {
		return "", nil
	}
	identity, err := runGitGCReadOnlyCommandContext(ctx, path, "show", "-s", "--format=%an <%ae>%n%cn <%ce>", sha)
	if err != nil {
		return "", err
	}
	const neutral = "Tevo Studio <automation@tevo-studio.invalid>"
	if strings.TrimSpace(identity) != neutral+"\n"+neutral {
		return "", nil
	}
	return sha, nil
}
