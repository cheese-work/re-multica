package daemon

import (
	"context"
	"time"
)

const (
	transcriptAttemptTimeout  = 5 * time.Second
	transcriptRetryBudget     = 30 * time.Second
	taskMessageReportAttempts = 10
)

// Retry a fixed batch independently of flush ticks. The reporter is serial,
// so new output stays behind this batch and cannot inherit its failures.
// The final flush has the same protection even when no more ticks will fire.
func (c *Client) reportTranscriptBatch(parent context.Context, taskID string, messages []TaskMessageData, interval time.Duration) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(parent, transcriptRetryBudget)
	defer cancel()
	delay := 250 * time.Millisecond
	for attempt := 1; ; attempt++ {
		attemptCtx, stop := context.WithTimeout(ctx, transcriptAttemptTimeout)
		next, err := c.ReportTaskMessages(attemptCtx, taskID, messages, interval)
		stop()
		if err == nil || !isTransientError(err) || attempt >= taskMessageReportAttempts {
			return next, err
		}
		if retrySleep(ctx, delay) != nil {
			return 0, err
		}
		delay = min(2*delay, 4*time.Second)
	}
}
