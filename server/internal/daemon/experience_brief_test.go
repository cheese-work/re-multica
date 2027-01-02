package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/experiencecard"
)

func TestExperienceCardsReachOpeningBrief(t *testing.T) {
	task := Task{IssueID: "target"}
	if got := BuildPrompt(task, "claude"); strings.Contains(got, "Relevant experience") {
		t.Fatal("empty cards added a section")
	}
	task.ExperienceCards = []experiencecard.BriefCandidate{{
		IssueID: "source", ClosedAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		Card: experiencecard.Card{Tried: "Focused regression", RecheckOn: "2027-01-09", Result: "works"},
	}}
	prompt := BuildPrompt(task, "claude")
	for _, text := range []string{"mention://issue/source", "2027-01-01", "2027-01-09", "Focused regression", "used", "not relevant"} {
		if !strings.Contains(prompt, text) {
			t.Errorf("experience block missing %q", text)
		}
	}
}

func TestExperienceDisposition(t *testing.T) {
	for output, want := range map[string]string{
		"Experience source: used":                                  "used",
		"Report\nExperience source: not relevant\n":                "not relevant",
		"Experience another: used":                                 "unreported",
		"Experience source: used\nExperience source: not relevant": "unreported",
	} {
		if got := experienceDisposition(output, "source"); got != want {
			t.Errorf("disposition for %q = %q, want %q", output, got, want)
		}
	}
}
