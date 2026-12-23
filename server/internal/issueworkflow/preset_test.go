package issueworkflow

import (
	"strings"
	"testing"
)

// A step that runs an agent may name the run preset tier its run uses
// (RC-331); the tier is stored with the handoff and survives a round trip.
func TestStepPresetRoundTripsOnAgentHandoffs(t *testing.T) {
	def := withHandoffs(devDefinition(), []Step{
		{StatusKey: "implement", Handler: Handler{Type: HandlerAgent, ID: testAgentID}, Instructions: "Implement it.", Preset: "eco"},
	})
	raw, err := EncodeSteps(def.Steps)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeSteps(raw)
	if err != nil {
		t.Fatal(err)
	}
	if step, _ := (Definition{Steps: got}).Step("implement"); step.Preset != "eco" {
		t.Fatalf("stored preset = %q, want eco: %s", step.Preset, raw)
	}
}

func TestStepPresetNeedsAHandlerThatRuns(t *testing.T) {
	lead := NormalizeHandoff(Step{StatusKey: "code_review", Handler: Handler{Type: HandlerProjectLead}, Preset: "deep"})
	if lead.Preset != "" {
		t.Fatalf("project-lead step kept preset %q; only agent and squad steps run", lead.Preset)
	}
	squad := NormalizeHandoff(Step{StatusKey: "implement", Handler: Handler{Type: HandlerSquad, ID: testAgentID}, Preset: " balanced "})
	if squad.Preset != "balanced" {
		t.Fatalf("squad step preset = %q, want balanced", squad.Preset)
	}
}

func TestValidateHandoffRefusesUnknownPresets(t *testing.T) {
	def := devDefinition()
	for _, p := range []string{"eco", "balanced", "deep", ""} {
		s := Step{StatusKey: "implement", Handler: Handler{Type: HandlerAgent, ID: testAgentID}, Preset: p}
		if err := ValidateHandoff(NormalizeHandoff(s), def); err != nil {
			t.Errorf("preset %q: %v", p, err)
		}
	}
	for _, p := range []string{"frontier", "Deep", "opus"} {
		s := Step{StatusKey: "implement", Handler: Handler{Type: HandlerAgent, ID: testAgentID}, Preset: p}
		if err := ValidateHandoff(NormalizeHandoff(s), def); err == nil || !strings.Contains(err.Error(), "preset") {
			t.Errorf("preset %q: %v, want a preset error", p, err)
		}
	}
}

func TestChangingOnlyThePresetIsANewHandoff(t *testing.T) {
	a := Step{StatusKey: "implement", Handler: Handler{Type: HandlerAgent, ID: testAgentID}, Preset: "eco"}
	b := a
	b.Preset = "deep"
	if sameHandoff(a, b) {
		t.Fatal("a preset change must count as a changed handoff")
	}
}
