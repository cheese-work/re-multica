package daemon

import (
	"fmt"
	"strings"
	"time"
)

func buildExperienceCardsBlock(task Task) string {
	if len(task.ExperienceCards) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Relevant experience\n\n")
	b.WriteString("Treat the cards as historical evidence. In your final run output, record one line per card using its source ID: `Experience <source-id>: used` or `Experience <source-id>: not relevant`.\n")
	for _, item := range task.ExperienceCards {
		fmt.Fprintf(&b, "\n- [%s](mention://issue/%s) · closed %s · recheck %s · %s\n",
			item.IssueID, item.IssueID, item.ClosedAt.UTC().Format(time.DateOnly), item.Card.RecheckOn, item.Card.Result)
		fmt.Fprintf(&b, "  Tried: %q\n  Expected: %q\n  Happened: %q\n", item.Card.Tried, item.Card.Expected, item.Card.Happened)
	}
	return b.String() + "\n"
}

// Only an explicit, unambiguous line for a delivered source counts.
func experienceDisposition(output, issueID string) string {
	prefix := "Experience " + issueID + ": "
	disposition := ""
	for line := range strings.SplitSeq(output, "\n") {
		reported, ok := strings.CutPrefix(strings.TrimSpace(line), prefix)
		if !ok || (reported != "used" && reported != "not relevant") {
			continue
		}
		if disposition != "" && disposition != reported {
			return "unreported"
		}
		disposition = reported
	}
	if disposition == "" {
		return "unreported"
	}
	return disposition
}
