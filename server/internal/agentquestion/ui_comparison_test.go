package agentquestion

import (
	"os"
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
	if legacy, err := Normalize(card); err != nil || legacy.UIComparison != nil {
		t.Fatalf("legacy preview without comparison: %v, %v", legacy.UIComparison, err)
	}
	_, err := NormalizeWithUIComparison(card, true)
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

func TestExistingPagePreviewsWithoutNewControl(t *testing.T) {
	for _, route := range []string{
		"/settings", "/settings?tab=appearance", "/settings?tab=workspace",
		"/issues/TST-1", "/issues", "/inbox", "/chat", "/docs", "/agents", "/runtimes",
	} {
		t.Run(route, func(t *testing.T) {
			surface := UISurface{Route: route, Role: "owner", Width: 390}
			card, err := Normalize(Payload{
				Gate: "preview", ConceptDecisionURL: "https://example.test/issues/design",
				UIComparison: &UIComparison{
					UISurface: surface, DraftScreenshot: "draft.png",
					CurrentPage: &CurrentPage{UISurface: surface,
						Commit: "8cc7b73b9f7273fc6933dbc0de8b209816604976", Screenshot: "current.png", Controls: []string{}},
				},
				Questions: []Question{{ID: "q", Title: "Approve?", Options: []Option{{ID: "approve", Label: "Approve"}, {ID: "revise", Label: "Revise"}}}},
			})
			if err != nil || len(card.Questions) != 1 {
				t.Fatalf("ordinary preview should remain a single question, got %+v (%v)", card, err)
			}
		})
	}
}

func TestUIComparisonEvidenceText(t *testing.T) {
	want, err := os.ReadFile("testdata/ui-comparison.md")
	if err != nil {
		t.Fatal(err)
	}
	comparison := UIComparison{CurrentPage: &CurrentPage{
		Commit: "8cc7b73b9f7273fc6933dbc0de8b209816604976", Controls: []string{"Pause"},
	}}
	got := comparison.EvidenceText(
		"/api/attachments/11111111-1111-4111-8111-111111111111/download",
		"/api/attachments/22222222-2222-4222-8222-222222222222/download",
	)
	if got != strings.TrimSuffix(string(want), "\n") {
		t.Fatalf("comparison Markdown differs from the mobile fixture:\n%s", got)
	}
}
