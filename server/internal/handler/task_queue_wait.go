package handler

import (
	"encoding/json"
	"strings"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type taskQueueWait struct {
	Reason    string `json:"reason"`
	Attempts  int    `json:"attempts,omitempty"`
	NextTryAt string `json:"next_try_at,omitempty"`
}

func taskQueueWaitFrom(task db.AgentTaskQueue) *taskQueueWait {
	if task.Status != "queued" {
		return nil
	}
	var state struct {
		ClaimError    string `json:"claim_source_error"`
		Attempts      int    `json:"claim_source_failures"`
		ReviewCI      bool   `json:"review_ci_delayed"`
		ReviewRuntime bool   `json:"review_runtime_deferred"`
	}
	_ = json.Unmarshal(task.Context, &state)
	// Stored errors can contain internal URLs or upstream response bodies.
	// Send fixed reason codes only, including for rows predating this endpoint.
	failure := strings.ToLower(strings.TrimSpace(state.ClaimError))
	wait := taskQueueWait{Attempts: state.Attempts}
	switch {
	case strings.HasPrefix(failure, "load review ci:") || strings.HasPrefix(failure, "load review runtime:"):
		wait.Reason = "review_evidence_unavailable"
		if strings.Contains(failure, "deadline exceeded") || strings.Contains(failure, "timed out") || strings.Contains(failure, "timeout") {
			wait.Reason = "review_evidence_timeout"
		}
	case failure != "" || state.Attempts > 0:
		wait.Reason = "claim_input_unavailable"
	case state.ReviewRuntime:
		wait.Reason = "review_evidence_unavailable"
	case state.ReviewCI:
		wait.Reason = "review_checks"
	default:
		return nil
	}
	if task.NotBefore.Valid {
		wait.NextTryAt = timestampToString(task.NotBefore)
	}
	return &wait
}
