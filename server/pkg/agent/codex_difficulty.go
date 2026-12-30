package agent

import (
	"strings"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func codexModelUnavailable(message string) bool {
	lower := strings.ToLower(message)
	return !taskfailure.ProviderSafetyRefusal(message) && strings.Contains(lower, "model") &&
		(taskfailure.Classify(message) == taskfailure.ReasonAgentModelNotFoundOrUnavailable ||
			strings.Contains(lower, "model is not available") || strings.Contains(lower, "model is unavailable"))
}
