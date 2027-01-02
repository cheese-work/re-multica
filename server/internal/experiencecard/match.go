package experiencecard

import (
	"cmp"
	"slices"
	"time"
)

const briefCardLimit = 3

type BriefCandidate struct {
	IssueID  string    `json:"issue_id"`
	ClosedAt time.Time `json:"closed_at"`
	Card     Card      `json:"card"`
}

// SelectForBrief ranks candidates that already passed the claim's visibility,
// audience and authorship checks.
func SelectForBrief(candidates []BriefCandidate, scopes []Scope) []BriefCandidate {
	var matches []BriefCandidate
	for _, candidate := range candidates {
		if slices.ContainsFunc(candidate.Card.AppliesTo, func(scope Scope) bool {
			return slices.Contains(scopes, scope)
		}) {
			matches = append(matches, candidate)
		}
	}
	slices.SortFunc(matches, func(a, b BriefCandidate) int {
		if (a.Card.Result == "avoid") != (b.Card.Result == "avoid") {
			if a.Card.Result == "avoid" {
				return -1
			}
			return 1
		}
		if byDate := b.ClosedAt.Compare(a.ClosedAt); byDate != 0 {
			return byDate
		}
		return cmp.Compare(a.IssueID, b.IssueID)
	})
	return matches[:min(len(matches), briefCardLimit)]
}
