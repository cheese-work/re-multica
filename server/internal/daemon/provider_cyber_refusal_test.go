package daemon

import (
	"testing"

	"github.com/multica-ai/multica/server/pkg/agent"
)

func TestCyberPolicyTakesPrecedenceOverFreshSessionRecovery(t *testing.T) {
	result := agent.Result{Status: "failed", Error: "code: cyber_policy", ResumeRejected: true}
	if shouldRetryWithFreshSession(result, "prior", 0, "codex") {
		t.Fatal("a policy refusal must end the run even when resume was rejected")
	}
	got, _ := reconcileFreshRetryResult(agent.Result{Status: "failed", Error: "stale session"}, nil, 0, result, 0, nil)
	if got.Error != result.Error {
		t.Fatalf("lost the refusal in a fresh attempt without a session: %q", got.Error)
	}
	result.Error = "stale session"
	if !shouldRetryWithFreshSession(result, "prior", 0, "codex") {
		t.Fatal("ordinary resume rejection lost its existing recovery")
	}
}
