package taskfailure

import "testing"

// Each rejection is an envelope one of the agent backends reports. Classify
// supplies the reason, as the server does.
func TestIsTransientProviderError(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{`API error (attempt 3): request failed: unexpected status code 503`, true},
		{`API error (attempt 3): request failed: 429 Too Many Requests`, true},
		{`OpenAI API error (503): no available channel`, true},
		{`API Error: 529 Overloaded`, true},
		{`unexpected status 503 Service Unavailable: upstream is down`, true},
		{`kimi provider error: provider.api_error: 503 upstream temporarily unavailable`, true},
		{`hermes provider error: HTTP 429: rate limit exceeded`, true},
		{`session/prompt: Internal error (code=-32603, data=upstream provider returned HTTP 429)`, true},
		{`Internal error (code=-32603, data=Encountered an error in the response stream: 503 service unavailable)`, true},
		{"UNAVAILABLE (code 503): service unavailable", true},
		{`{"trae_error_info":{"response_stream_disconnected":{"http_status_code":503}}}`, true},
		{"HTTP 429\n[codebuddy protocol: exit_code=0 stdout_bytes=1]", true},

		{`API Error: 500 Internal server error`, true},
		{`API Error: 502 Upstream authentication failed`, true},
		{`unexpected status 502 Bad Gateway: Upstream service temporarily unavailable, url: https://example.invalid/v1/responses`, true},
		{`API Error: 504 Gateway Timeout`, true},
		{`API error (attempt 3): request failed: unexpected status code 502`, true},
		{`{"trae_error_info":{"response_stream_disconnected":{"http_status_code":502}}}`, true},

		{`deploy check failed: HTTP 502 Bad Gateway`, false},
		{`health check: unexpected status code 504`, false},
		{`API Error: 401 Upstream authentication failed`, false},
		{`API Error: 403 Forbidden`, false},
		{`API Error: 501 Not Implemented`, false},
		{`deploy check failed: HTTP 503 Service Unavailable`, false},
		{`health check: unexpected status code 503`, false},
		{`exit status 1 after 429 events`, false},
		{`API Error: 401 invalid api key`, false},
		{`API Error: 429 You've hit your limit`, false},
	} {
		if got := IsTransientProviderError(Classify(tc.raw).String(), tc.raw); got != tc.want {
			t.Errorf("IsTransientProviderError(%q) = %v, want %v (reason %s)", tc.raw, got, tc.want, Classify(tc.raw))
		}
	}
}
