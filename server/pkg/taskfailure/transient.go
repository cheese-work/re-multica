package taskfailure

import (
	"regexp"
	"strings"
)

// transientProviderStatusRe matches the envelopes agent backends report around
// a 429 / 500 / 502 / 503 / 504 / 529, or the matching Anthropic error types. A bare number, or an
// "HTTP 503" or status code from a tool call, is not provider evidence.
var transientProviderStatusRe = regexp.MustCompile(
	`(?:(?:api error:|api error \(|api error \(attempt \d+\): request failed:(?: unexpected status code)?` +
		`|provider\.api_error:|provider error: http|provider returned http|response stream:` +
		`|unexpected status|last status:|api_error_status["']?\s*[:=]|"http_status_code"\s*:` +
		`|(?:unavailable|resource_exhausted) \(code|request rejected \(|\[http)\s*(?:429|500|502|503|504|529)(?:[^0-9a-z]|$))` +
		`|"type"\s*:\s*"(?:overloaded|rate_limit)_error"` +
		// CodeBuddy leads with the status and ends with its protocol line.
		`|^http (?:429|500|502|503|504|529)\b[^\n]*\n\[codebuddy protocol:`)

// IsTransientProviderError reports whether a failure is a provider rejection
// that clears by waiting. reason keeps quota, auth and billing failures out even
// when they arrive with one of these status codes.
func IsTransientProviderError(reason, rawError string) bool {
	switch Reason(reason) {
	case ReasonAgentProviderCapacityOrRateLimit, ReasonAgentProviderServerError:
		return transientProviderStatusRe.MatchString(strings.ToLower(rawError))
	}
	return false
}
