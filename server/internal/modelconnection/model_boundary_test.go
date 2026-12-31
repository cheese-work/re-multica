package modelconnection

import "testing"

func TestRC1153ModelBoundary(t *testing.T) {
	for _, tc := range []struct {
		model   string
		allowed bool
	}{
		{"claude-sonnet-5-6", true},
		{"claude-opus-5-6", true},
		{"claude-haiku-4-5-20251001", false},
		{"claude-fable-5-2", false},
		{"unknown-fixture-model", false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			payload := []byte(`{"model":"` + tc.model + `","max_tokens":32000,"messages":[{"role":"user","content":"OK"}]}`)
			_, profile, err := ValidateRequest("messages", payload)
			if err == nil && (profile.inputLimit <= 0 || profile.outputLimit <= 0 ||
				profile.input <= 0 || profile.output <= 0 || profile.cacheWrite < profile.input || profile.cacheRead <= 0 ||
				profile.reservation() <= 0 || profile.reservation() > Budget) {
				t.Fatal("allowed model lacks a bounded billable profile")
			}
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed = %v, want %v (error: %v)", err == nil, tc.allowed, err)
			}
		})
	}
}
