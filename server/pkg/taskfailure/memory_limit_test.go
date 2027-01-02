package taskfailure

import "testing"

func TestMemoryScopeFailure(t *testing.T) {
	const raw = "claude exited with error: exit status 137; claude stderr: [claude-code:unrecognized_model] {\"query_source\":\"sdk\"}\n" +
		"multica memory scope: multica-run-00000000-0000-4000-8000-000000000001.scope was killed (memory limit 1140850688 bytes)"
	const want Reason = "resource_exhausted.memory"
	if got := Classify(raw); got != want {
		t.Errorf("scope kill classified as %s, want %s", got, want)
	}
	if got := NormalizeDaemonReason("agent_error.process_failure", raw); got != want {
		t.Errorf("legacy daemon scope kill classified as %s, want %s", got, want)
	}
	if got := Classify("claude exited with error: exit status 137"); got != ReasonAgentProcessFailure {
		t.Errorf("bare exit classified as %s, want process failure", got)
	}
}
