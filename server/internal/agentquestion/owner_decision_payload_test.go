package agentquestion

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRewriteAnswerPreservesDecisionExpiry(t *testing.T) {
	raw := []byte(`{"question_comment_id":"question","decision_expires_at":"2027-01-31T00:00:00Z","note":"private-token"}`)
	_, rewritten, changed, _ := RewriteAnswerComment("", nil, raw, func(text string, _ int) string {
		return strings.ReplaceAll(text, "private-token", "[redacted]")
	}, 300)
	var answer AnswerPayload
	if err := json.Unmarshal(rewritten, &answer); err != nil {
		t.Fatal(err)
	}
	expiry := time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)
	if !changed || answer.Note != "[redacted]" || answer.DecisionExpiresAt == nil || !answer.DecisionExpiresAt.Equal(expiry) {
		t.Fatalf("unexpected rewritten answer: %s", rewritten)
	}
}
