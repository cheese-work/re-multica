package handler

import (
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestTaskQueueWaitNamesCurrentReason(t *testing.T) {
	for _, tc := range []struct{ name, status, context, want string }{
		{"no runtime may take it", "queued", `{"review_unknown_author_lab":false}`, "review_no_runtime"},
		{"unknown author lab", "queued", `{"review_unknown_author_lab":true}`, "review_author_unknown"},
		{"wins over an earlier CI wait", "queued", `{"review_unknown_author_lab":false,"review_ci_delayed":true}`, "review_no_runtime"},
		{"unreadable evidence comes first", "queued", `{"review_unknown_author_lab":false,"review_runtime_deferred":true}`, "review_evidence_unavailable"},
		{"a runtime may take it again", "queued", `{"review_runtime_wait":{"subject":"commit a"}}`, ""},
		{"CI lookup still failing", "queued", `{"review_ci_delayed":true,"review_ci_unavailable":true,"claim_source_error":"load review CI: context deadline exceeded","claim_source_failures":2}`, "review_evidence_timeout"},
		{"CI lookup works again", "queued", `{"review_ci_delayed":true,"review_ci_unavailable":false,"claim_source_error":"load review CI: context deadline exceeded","claim_source_failures":2}`, "review_checks"},
		{"another error stays", "queued", `{"review_ci_delayed":true,"review_ci_unavailable":false,"claim_source_error":"load skill: timeout","claim_source_failures":1}`, "claim_input_unavailable"},
		{"merge conflict", "queued", `{"review_ci_delayed":true,"review_ci_unavailable":false,"review_ci_conflict_head":"abc"}`, "review_conflict"},
		{"started", "running", `{"review_unknown_author_lab":false}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			if wait := taskQueueWaitFrom(db.AgentTaskQueue{Status: tc.status, Context: []byte(tc.context)}); wait != nil {
				got = wait.Reason
			}
			if got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}
