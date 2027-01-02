package handler

import (
	"context"
	"log/slog"
	"time"

	"github.com/multica-ai/multica/server/internal/featureflags"
)

// RetryAgentReviews retries a bounded set of unreadable or failed status writes.
// Revoked reviews retain an empty head, so retry can never restore their success.
func (h *Handler) RetryAgentReviews(ctx context.Context) {
	if !featureflags.AgentReviewStatusEnabled(ctx, h.FeatureFlags) {
		return
	}
	batch, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	prs, err := h.Queries.ListAgentReviewRetries(batch)
	if err != nil {
		slog.Warn("agent-review: list retries failed", "err", err)
		return
	}
	for _, pr := range prs {
		if batch.Err() != nil {
			return
		}
		h.postAgentReview(batch, pr, pr.HeadSha) // not a new event: keeps the backoff
	}
}

// RunAgentReviewRetries shares the server's background-worker lifecycle.
func (h *Handler) RunAgentReviewRetries(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			batch, cancel := context.WithTimeout(ctx, 10*time.Second)
			if err := h.routeWorkspaceSettingsReviews(batch); err != nil && ctx.Err() == nil {
				slog.Warn("workspace settings review dispatch failed", "err", err)
			}
			cancel()
			if err := h.routeQueuedReviews(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("review runtime sweep failed", "err", err)
			}
			h.RetryAgentReviews(ctx)
			if err := h.observeMergeStalls(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("passed PR merge observation failed", "err", err)
			}
		}
	}
}
