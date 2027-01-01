package agentquestion

import (
	"strings"
	"testing"
)

func TestStopPreviewRequiresCurrentPage(t *testing.T) {
	card := Payload{
		Gate: "preview", ConceptDecisionURL: "https://example.test/issues/design#owner",
		Text: "Review the Stop-off frame on Settings > General.",
		Questions: []Question{{
			ID: "stop", Title: "Approve the Stop control?",
			Options: []Option{{ID: "approve", Label: "Approve"}, {ID: "revise", Label: "Revise"}},
		}},
	}
	_, err := Normalize(card)
	if err == nil || !strings.Contains(err.Error(), "ui_comparison") {
		t.Fatalf("expected missing current-page evidence to be refused, got %v", err)
	}

	surface := UISurface{Route: "/settings?tab=workspace", Role: "owner", Width: 1440}
	card.UIComparison = &UIComparison{
		UISurface: surface, DraftScreenshot: "stop-off-1440.png", AddsControl: true,
		CurrentPage: &CurrentPage{UISurface: surface, Screenshot: "settings-workspace-1440-light.png",
			Commit: "8cc7b73b9f7273fc6933dbc0de8b209816604976", Controls: []string{"Reason", "Pause"}},
	}
	normalized, err := Normalize(card)
	if err != nil || len(normalized.Questions) != 2 || normalized.Questions[1].ID != "control_placement" {
		t.Fatalf("expected a control placement question with the matching capture, got %+v (%v)", normalized, err)
	}
	again, err := Normalize(normalized)
	if err != nil || len(again.Questions) != 2 {
		t.Fatalf("normalization repeated the control question: %+v (%v)", again, err)
	}
	card.UIComparison.CurrentPage.Width = 390
	if _, err := Normalize(card); err == nil {
		t.Fatal("accepted a mobile capture for the desktop design")
	}
}
