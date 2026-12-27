package execenv

import (
	"strings"
	"testing"
)

func TestCommentTriggerDoesNotForbidDeliverableHandoff(t *testing.T) {
	if !strings.Contains(issueStatusNoWriteRule, "A comment trigger does not forbid") {
		t.Fatal("comment-started delivery lacks an explicit workflow handoff rule")
	}
}
