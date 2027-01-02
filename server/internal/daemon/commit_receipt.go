package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/gitguard"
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
		Path    string   `json:"path"`
		SHA     string   `json:"sha"`
		Sources []string `json:"sources"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil || !filepath.IsAbs(req.Path) || !receiptSHA.MatchString(req.SHA) {
		http.Error(w, "invalid commit checkout path", http.StatusBadRequest)
		return
	}
	if len(req.Sources) > 512 || slices.ContainsFunc(req.Sources, func(sha string) bool {
		return sha == req.SHA || !receiptSHA.MatchString(sha)
	}) {
		http.Error(w, "invalid rewrite sources", http.StatusBadRequest)
		return
	}
	checkoutPath := filepath.Clean(req.Path)
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	d.repoCheckoutTasksMu.RLock()
	checkout, registered := task.commitCheckouts[checkoutPath]
	d.repoCheckoutTasksMu.RUnlock()
	if !registered {
		checkout.url = reusedCommitCheckoutURL(ctx, task, checkoutPath)
		if checkout.url == "" {
			http.Error(w, "commit receipt requires a registered managed checkout", http.StatusConflict)
			return
		}
	}
	sources := req.Sources
	if len(sources) > 0 {
		// post-rewrite runs after rebase and can report more than the tip.
		if req.SHA == checkout.initialSHA || !neutralCommit(ctx, checkoutPath, req.SHA) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if _, err := runGitGCReadOnlyCommandContext(ctx, checkoutPath, "merge-base", "--is-ancestor", req.SHA, "HEAD"); err != nil {
			http.Error(w, "rewritten commit is outside current history", http.StatusConflict)
			return
		}
	} else {
		sha, action, prior, err := neutralCommitChange(ctx, checkoutPath, checkout.initialSHA)
		if err != nil {
			http.Error(w, "could not inspect managed commit", http.StatusBadGateway)
			return
		}
		if sha != req.SHA {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		sources, err = previousCommitSources(checkoutPath, sha, action, prior)
		if err != nil {
			http.Error(w, "could not establish prior commit authors", http.StatusConflict)
			return
		}
	}
	if d.client == nil {
		http.Error(w, "daemon client unavailable", http.StatusServiceUnavailable)
		return
	}
	path := fmt.Sprintf("/api/daemon/workspaces/%s/github/commit-receipts", task.WorkspaceID)
	body := map[string]any{"repo_url": checkout.url, "sha": req.SHA, "task_id": task.TaskID, "sources": sources}
	if err := d.client.postJSONWithRetry(ctx, path, body, nil, []time.Duration{200 * time.Millisecond}); err != nil {
		d.logger.Warn("could not store commit receipt", "task_id", task.TaskID, "sha", req.SHA, "error", err)
		http.Error(w, "could not store commit receipt", http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func neutralCommitChange(ctx context.Context, path, initialSHA string) (sha, action, prior string, err error) {
	log, err := runGitGCReadOnlyCommandContext(ctx, path, "reflog", "-2", "--format=%H%x00%gs", "HEAD")
	if err != nil {
		return "", "", "", err
	}
	latest, previous, _ := strings.Cut(strings.TrimSpace(log), "\n")
	sha, action, _ = strings.Cut(latest, "\x00")
	prior, _, _ = strings.Cut(previous, "\x00")
	createsCommit := strings.HasPrefix(action, "commit:") || strings.HasPrefix(action, "commit (") ||
		strings.HasPrefix(action, "cherry-pick:") || strings.HasPrefix(action, "revert:") ||
		(strings.HasPrefix(action, "merge ") && !strings.Contains(action, ": Fast-forward"))
	if !createsCommit || !receiptSHA.MatchString(sha) || sha == initialSHA || !neutralCommit(ctx, path, sha) {
		return "", "", "", nil
	}
	return sha, action, prior, nil
}

func neutralCommit(ctx context.Context, path, sha string) bool {
	identity, err := runGitGCReadOnlyCommandContext(ctx, path, "show", "-s", "--format=%an <%ae>%n%cn <%ce>", sha)
	const neutral = "Tevo Studio <automation@tevo-studio.invalid>"
	return err == nil && strings.TrimSpace(identity) == neutral+"\n"+neutral
}

func reusedCommitCheckoutURL(ctx context.Context, task activeRepoCheckoutTask, path string) string {
	root, err := filepath.EvalSymlinks(task.WorkDir)
	if err != nil || task.WorkDir == "" || task.AgentGitIdentityMode != "bot" || !isPathWithin(root, path) {
		return ""
	}
	repo, err := gitguard.Resolve(path)
	if err != nil || repo.WorkTree != path {
		return ""
	}
	marker, err := gitguard.ReadFile(path, "multica-commit-trailer")
	if err != nil || strings.TrimSpace(string(marker)) != repocache.CoAuthorTrailerNone {
		return ""
	}
	origin, err := runGitGCReadOnlyCommandContext(ctx, path, "config", "--get", "remote.origin.url")
	if err != nil || !repocache.IsTevoGitHubRepository(strings.TrimSpace(origin)) {
		return ""
	}
	return strings.TrimSpace(origin)
}

func previousCommitSources(path, sha, action, oldSHA string) ([]string, error) {
	marker, err := gitguard.ReadFile(path, "multica-squash-sources")
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	fields := strings.Fields(string(marker))
	var sources []string
	if strings.HasPrefix(action, "cherry-pick:") {
		// A clean cherry-pick can omit its source SHA from both reflog and
		// commit metadata. Record the run while keeping authorship unknown.
		sources = append(sources, strings.Repeat("0", 40))
	}
	if strings.HasPrefix(action, "commit (amend):") {
		if !receiptSHA.MatchString(oldSHA) {
			return nil, fmt.Errorf("amend has no prior SHA")
		}
		sources = append(sources, oldSHA)
	}
	if len(fields) > 0 && fields[0] == oldSHA {
		if len(fields) == 1 || len(fields) > 512 || slices.ContainsFunc(fields[1:], func(s string) bool { return !receiptSHA.MatchString(s) || s == sha }) {
			return nil, fmt.Errorf("squash has no valid source commits")
		}
		sources = append(sources, fields[1:]...)
	} else if strings.HasPrefix(action, "commit (squash):") && len(sources) == 0 {
		return nil, fmt.Errorf("squash has no source commits")
	}
	return sources, nil
}
