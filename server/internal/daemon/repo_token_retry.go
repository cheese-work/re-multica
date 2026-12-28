package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	// The gh CLI allows 8s for daemon auth, the Git helper 10s, and checkout 5m.
	repoTokenRetryBudget    = 7500 * time.Millisecond
	repoTokenAttemptTimeout = 5 * time.Second
	repoTokenMaxAttempts    = 3
)

// issueGitHubRepoTokenWithRetry retries only the managed repository credential
// request. Each attempt uses the same workspace, task and repository scope.
func (c *Client) issueGitHubRepoTokenWithRetry(ctx context.Context, task activeRepoCheckoutTask, repoURL string) (*GitHubRepoTokenResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, repoTokenRetryBudget)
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

		attemptCtx, cancelAttempt := context.WithTimeout(ctx, repoTokenAttemptTimeout)
		resp, err := c.IssueGitHubRepoToken(attemptCtx, task.WorkspaceID, task.TaskID, repoURL)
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
