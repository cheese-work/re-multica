package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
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
	d.mu.Lock()
	repos := map[string]bool{}
	if ws := d.workspaces[task.WorkspaceID]; ws != nil {
		for repo := range ws.allowedRepoURLs {
			repos[repo] = true
		}
		for repo := range ws.taskRepoURLs {
			repos[repo] = true
		}
	}
	d.mu.Unlock()
	for repo := range repos {
		auth, active := d.resolveGHAuthForBearer(ctx, bearer, task, ghAuthRequest{RepoURL: repo})
		if !active {
			return ghAuthResponse{}, false
		}
		if auth.Mode != "bot" || auth.Token == "" {
			continue
		}
		if reviewThreadsInRepo(ctx, auth.Token, repo, ids) && d.isActiveRepoCheckoutTask(bearer, task.TaskID) {
			return auth, true
		}
	}
	return ghAuthResponse{}, false
}

func reviewThreadsInRepo(ctx context.Context, token, repo string, ids []string) bool {
	body, _ := json.Marshal(map[string]any{
		"query":     `query($ids:[ID!]!){nodes(ids:$ids){__typename ... on PullRequestReviewThread{pullRequest{repository{nameWithOwner}}}}}`,
		"variables": map[string]any{"ids": ids},
	})
	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.github.com/graphql", bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	// Refuse redirects so credentials never follow an unexpected endpoint.
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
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
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil || len(result.Errors) > 0 || len(result.Data.Nodes) != len(ids) {
		return false
	}
	for _, node := range result.Data.Nodes {
		if node == nil || node.Type != "PullRequestReviewThread" || !strings.EqualFold(repoIdentity("https://github.com/"+node.PullRequest.Repository.Name), repoIdentity(repo)) {
			return false
		}
	}
	return true
}
