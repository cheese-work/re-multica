package experiencecard

import (
	"slices"
	"testing"
	"time"
)

func TestSelectForBrief(t *testing.T) {
	repo := Scope{Kind: "repo", Value: "example/repo"}
	otherKind := Scope{Kind: "tool", Value: repo.Value}
	candidate := func(id, result string, day int, scope Scope) BriefCandidate {
		return BriefCandidate{
			IssueID: id, ClosedAt: time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC),
			Card: Card{Result: result, AppliesTo: []Scope{scope}},
		}
	}
	candidates := []BriefCandidate{
		candidate("newest", "works", 31, repo),
		candidate("older", "works", 30, repo),
		candidate("b", "avoid", 29, repo),
		candidate("a", "avoid", 29, repo),
		candidate("wrong-kind", "avoid", 31, otherKind),
	}
	results := SelectForBrief(candidates, []Scope{repo})
	var ids []string
	for _, result := range results {
		ids = append(ids, result.IssueID)
	}
	if !slices.Equal(ids, []string{"a", "b", "newest"}) {
		t.Fatalf("selected %v", ids)
	}
	if candidates[0].IssueID != "newest" {
		t.Fatal("selection changed the source order")
	}
	if got := SelectForBrief(candidates, nil); len(got) != 0 {
		t.Fatalf("scope-less run received %d cards", len(got))
	}
}
