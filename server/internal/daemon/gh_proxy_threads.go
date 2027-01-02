package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/repocache"
)

// Resolve nodes with the SAME single-repository token the run can obtain for
// REST. Never mint an installation-wide token to discover an unknown node.
func (d *Daemon) reviewThreadAuth(ctx context.Context, bearer string, task activeRepoCheckoutTask, ids []string) (ghAuthResponse, bool) {
	if len(ids) > 20 {
		return ghAuthResponse{}, false
	}
	if task.TaskCtx != nil {
		requestCtx := ctx
		ctx = task.TaskCtx
		var cancelTask context.CancelFunc
		ctx, cancelTask = context.WithCancel(ctx)
		stop := context.AfterFunc(requestCtx, cancelTask)
		defer stop()
		defer cancelTask()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// The claim already supplies this run's repository scope, including
	// workspace repos when the claim uses workspace defaults.
	d.mu.Lock()
	var repos []string
	if ws := d.workspaces[task.WorkspaceID]; ws != nil {
		for repo := range ws.taskRepoRefs[task.TaskID] {
			repos = append(repos, repo)
		}
	}
	d.mu.Unlock()

	failures := make(map[string]int)
	for _, repo := range repos {
		if ctx.Err() != nil {
			break
		}
		auth, active := d.resolveGHAuthForBearer(ctx, bearer, task, ghAuthRequest{RepoURL: repo})
		if !active {
			return ghAuthResponse{}, false
		}
		if auth.Mode != "bot" || auth.Token == "" {
			failures["token_unavailable"]++
			continue
		}
		if failure := reviewThreadLookupFailure(ctx, auth.Token, repo, ids); failure != "" {
			failures[failure]++
			continue
		}
		if ctx.Err() == nil && d.isActiveRepoCheckoutTask(bearer, task.TaskID) {
			return auth, true
		}
		break
	}
	d.logger.Info("gh auth proxy: review thread repository lookup failed",
		"task_id", task.TaskID,
		"candidate_count", len(repos),
		"failures", failures,
		"context_error", ctx.Err(),
	)
	return ghAuthResponse{}, false
}

// Return a diagnostic code on failure. GitHub bodies, URLs, and transport
// errors can contain sensitive data and must not reach the lookup log.
func reviewThreadLookupFailure(ctx context.Context, token, repo string, ids []string) string {
	body, _ := json.Marshal(map[string]any{
		"query":     `query($ids:[ID!]!){nodes(ids:$ids){__typename ... on PullRequestReviewThread{pullRequest{repository{nameWithOwner}}}}}`,
		"variables": map[string]any{"ids": ids},
	})
	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.github.com/graphql", bytes.NewReader(body))
	if err != nil {
		return "request_error"
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	// Refuse redirects so credentials never follow an unexpected endpoint.
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "transport_error"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("http_%d", resp.StatusCode)
	}
	var result struct {
		Errors []json.RawMessage `json:"errors"`
		Data   struct {
			Nodes []*struct {
				Type        string `json:"__typename"`
				PullRequest struct {
					Repository struct {
						Name string `json:"nameWithOwner"`
					} `json:"repository"`
				} `json:"pullRequest"`
			} `json:"nodes"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil {
		return "invalid_response"
	}
	if len(result.Errors) > 0 {
		return "graphql_errors"
	}
	if len(result.Data.Nodes) != len(ids) {
		return "incomplete_response"
	}
	for _, node := range result.Data.Nodes {
		if node == nil || node.Type != "PullRequestReviewThread" {
			return "review_thread_unavailable"
		}
		if !strings.EqualFold(repocache.RepositoryIdentity("https://github.com/"+node.PullRequest.Repository.Name), repocache.RepositoryIdentity(repo)) {
			return "repository_mismatch"
		}
	}
	return ""
}
