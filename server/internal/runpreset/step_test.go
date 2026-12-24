package runpreset

import (
	"errors"
	"testing"
)

// A workflow step names a tier; Bind still picks the one the step's work
// class may use, so Eco without cleared evidence runs Balanced and only a
// Deep step reaches the Deep tier (RC-331).
func TestStepBindingRunsCheapTiersAndReservesDeep(t *testing.T) {
	d := doc(t)
	for _, tc := range []struct {
		step  Tier
		eco   *Evidence
		tier  Tier
		model string
	}{
		{Eco, trusted(), Eco, "small"},
		{Eco, nil, Balanced, "normal"},
		{Balanced, trusted(), Balanced, "normal"},
		{Deep, nil, Deep, "large"},
	} {
		work, ok := StepWork(tc.step)
		if !ok {
			t.Fatalf("StepWork(%q) refused a known tier", tc.step)
		}
		got, err := BindWork(d, "w", "a", "r", work, tc.eco, false, supportsAll)
		if err != nil || got.Option.Tier != tc.tier || got.Option.Model != tc.model {
			t.Errorf("step %s: got %s/%q, %v; want %s/%q", tc.step, got.Option.Tier, got.Option.Model, err, tc.tier, tc.model)
		}
	}
}

func TestStepWorkRefusesUnknownPresets(t *testing.T) {
	for _, p := range []Tier{"", "Deep", "frontier", "eco "} {
		if _, ok := StepWork(p); ok {
			t.Errorf("StepWork(%q) accepted an unknown preset", p)
		}
	}
}

// Frontier escalation is never a fallback: a cheap step whose cheap tiers
// are unavailable is refused, not moved up to Deep.
func TestCheapStepNeverEscalatesToDeep(t *testing.T) {
	d := doc(t)
	delete(d.Tiers, Balanced)
	for _, step := range []Tier{Eco, Balanced} {
		work, _ := StepWork(step)
		got, err := BindWork(d, "w", "a", "r", work, trusted(), false, supportsAll)
		if !errors.Is(err, ErrDenied) || got.Option.Model == "large" {
			t.Errorf("step %s without Balanced: got %+v, %v; want ErrDenied", step, got.Option, err)
		}
	}
}

// Every tier runs on the agent's own runtime, so a step preset cannot move a
// reviewer to another provider and so to another model lab.
func TestStepBindingKeepsTheAgentsRuntime(t *testing.T) {
	for _, step := range []Tier{Eco, Balanced, Deep} {
		work, _ := StepWork(step)
		if _, err := BindWork(doc(t), "w", "a", "other-lab-runtime", work, trusted(), false, supportsAll); !errors.Is(err, ErrDenied) {
			t.Errorf("step %s on another runtime: %v, want ErrDenied", step, err)
		}
		got, err := BindWork(doc(t), "w", "a", "r", work, trusted(), false, supportsAll)
		if err != nil || got.Cohort.Runtime != "r" {
			t.Errorf("step %s: runtime %q, %v; want the agent's runtime r", step, got.Cohort.Runtime, err)
		}
	}
}
