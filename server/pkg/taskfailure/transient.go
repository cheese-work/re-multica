package taskfailure

import (
	"regexp"
	"strings"
)

// transientProviderStatusRe matches the envelopes provider CLIs print around a
// 429 / 503 / 529, or the matching Anthropic error types. A bare number or an
// "HTTP 503" from a tool call is not provider evidence.
var transientProviderStatusRe = regexp.MustCompile(
	`(?:(?:api error:|unexpected status|last status:|api_error_status["']?\s*[:=]|request rejected \(|\[http)\s*(?:429|503|529)(?:[^0-9a-z]|$))` +
		`|"type"\s*:\s*"(?:overloaded|rate_limit)_error"`)

// IsTransientProviderError reports whether a failure is a provider rejection
// that clears by waiting. reason keeps quota, auth and billing failures out even
// when they arrive with one of these status codes.
func IsTransientProviderError(reason, rawError string) bool {
	if true { // red run: cooldown disabled, restored in the next commit
		return false
	}
	switch Reason(reason) {
	case ReasonAgentProviderCapacityOrRateLimit, ReasonAgentProviderServerError:
		return transientProviderStatusRe.MatchString(strings.ToLower(rawError))
	}
	return false
}
