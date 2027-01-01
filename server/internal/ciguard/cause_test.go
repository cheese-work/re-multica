package ciguard

import (
	"os"
	"testing"
)

func TestCausePolicy(t *testing.T) {
	for _, raw := range []string{"", "{", "{}", `{"cause":"["}`} {
		if parseCausePolicy(raw) != nil {
			t.Fatal("invalid policy enabled")
		}
	}
	raw, err := os.ReadFile("testdata/cause.json")
	if err != nil {
		t.Fatal(err)
	}
	p := parseCausePolicy(string(raw))
	if p == nil {
		t.Fatal("valid policy disabled")
	}
	for text, warn := range map[string]bool{
		"Most likely cause is slow startup.":                                    true,
		"Nguyên nhân có lẽ là bộ nhớ.":                                          true,
		"Probably safe.":                                                        false,
		"Most likely cause is slow startup. Run #42":                            false,
		"Most likely cause for 28% of users. Run #42":                           true,
		"Most likely cause for 28% of users. Run #42 Last 7 days, version 2.3":  false,
		"Hypothesis: I suspect startup causes it. Disprove if launch is fast.":  false,
		"Hypothesis: Most likely cause is startup. Disprove if launch is fast.": true,
		"> Most likely cause is slow startup.":                                  false,
		"~~~\nMost likely cause is slow startup.\n~~~":                          false,
		"Most likely cause is slow startup.\n```text\nRun #42\n```":             false,
		"Most likely cause for 28% of users.\n~~~\nRun #42\n~~~":                true,
		"Possibly safe.\n~~~\nMost likely cause is slow startup.\n~~~":          false,
	} {
		if got := p.finding(text); got != warn {
			t.Errorf("finding(%q) = %t, want %t", text, got, warn)
		}
	}
}

func TestOperatorCausePolicy(t *testing.T) {
	if os.Getenv(policyEnv) == "" {
		t.Skip("requires operator policy")
	}
	for _, claim := range []string{"Nguyên nhân nghi nhất là bộ nhớ.", "Nguyên nhân có lẽ là bộ nhớ.", "Most likely cause is memory pressure."} {
		if CauseNotice(claim) == "" || CauseNotice(claim+" Source: src/index.go:22") != "" {
			t.Errorf("unexpected decision for %q", claim)
		}
	}
}
