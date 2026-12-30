package taskfailure

import "testing"

func TestCyberPolicyFailure(t *testing.T) {
	const want = ReasonAgentProviderContentFilter
	for _, message := range []string{
		`HTTP 200: {"type":"response.failed","response":{"error":{"code":"cyber_policy"}}}`,
		`API Error: 502 {"error":{"code":"cyber_policy"}}`,
		`API Error: 403: This content was flagged for possible cybersecurity risk.`,
	} {
		if got := Classify(message); got != want {
			t.Errorf("Classify(%q) = %q, want %q", message, got, want)
		}
		for _, old := range []Reason{ReasonAgentUnknown, ReasonAgentProviderNetwork, ReasonAgentProviderAuthOrAccess, ReasonAgentProviderQuotaLimit, ReasonAgentProviderServerError} {
			if got := NormalizeDaemonReason(old.String(), message); got != want {
				t.Errorf("NormalizeDaemonReason(%q, %q) = %q, want %q", old, message, got, want)
			}
		}
	}
	for _, message := range []string{
		`stream disconnected before completion: code=cyber_policy_unavailable`,
		`stream disconnected before completion: code="cyber_policy service unavailable"`,
		`stream disconnected before completion: read cyber_policy.go`,
		`stream disconnected before completion`,
	} {
		if got := NormalizeDaemonReason(ReasonAgentProviderNetwork.String(), message); got != ReasonAgentProviderNetwork {
			t.Errorf("network failure %q became %q", message, got)
		}
	}
}
