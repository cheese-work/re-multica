package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"
)

const repoTokenMaxAttempts = 3

type repoTokenRetryLimits struct {
	attemptTimeout time.Duration
	budget         time.Duration
}

var (
	// The gh CLI allows 8s for daemon auth. Keep its original 5s attempt.
	ghRepoTokenLimits = repoTokenRetryLimits{attemptTimeout: 5 * time.Second, budget: 7500 * time.Millisecond}
	// The Git credential helper's curl process allows 10s for the response.
	gitCredentialRepoTokenLimits = repoTokenRetryLimits{attemptTimeout: 8 * time.Second, budget: 9500 * time.Millisecond}
	// Checkout allows 5m for the entire command. Keep the original 30s
	// control-plane client timeout and cap the extra time spent on retries.
	checkoutRepoTokenLimits = repoTokenRetryLimits{attemptTimeout: 30 * time.Second, budget: 35 * time.Second}
)

// issueGitHubRepoTokenWithRetry retries only the managed repository credential
// request. Each attempt uses the same workspace, task and repository scope.
func (c *Client) issueGitHubRepoTokenWithRetry(ctx context.Context, task activeRepoCheckoutTask, repoURL string, limits repoTokenRetryLimits) (*GitHubRepoTokenResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, limits.budget)
	defer cancel()
	if task.TaskCtx != nil {
		stop := context.AfterFunc(task.TaskCtx, cancel)
		defer stop()
	}

	for attempt := 1; ; attempt++ {
		if task.TaskCtx != nil && task.TaskCtx.Err() != nil {
			return nil, task.TaskCtx.Err()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		attemptCtx, cancelAttempt := context.WithTimeout(ctx, limits.attemptTimeout)
		resp, err := c.issueGitHubReposToken(attemptCtx, task.WorkspaceID, task.TaskID, []string{repoURL}, task.GitHubReadGrant)
		cancelAttempt()

		if task.TaskCtx != nil && task.TaskCtx.Err() != nil {
			return nil, task.TaskCtx.Err()
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if attempt == repoTokenMaxAttempts || !isRetryableRepoTokenError(err) {
			return resp, err
		}
		if err := retrySleep(ctx, 100*time.Millisecond<<uint(attempt-1)); err != nil {
			return nil, err
		}
	}
}

func isRetryableRepoTokenError(err error) bool {
	var requestErr *requestError
	if errors.As(err, &requestErr) {
		switch requestErr.StatusCode {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		default:
			return false
		}
	}
	var transportErr *url.Error
	return !errors.Is(err, context.Canceled) &&
		(errors.As(err, &transportErr) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF))
}
