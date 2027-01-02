package agentquestion

import (
	"strings"
	"testing"
)

func TestRC638PreviewRefused(t *testing.T) {
	for _, p := range []Payload{{Gate: "preview"}, {DecisionKind: "gate2_preview"}} {
		p.Text = `**Hỏi anh:** duyệt giao diện "Kiểu 3: một thanh gọn" của [PR 367](https://github.com/cheese-work/doop/pull/367). Nếu duyệt, em gộp và doop lên production ở đợt deploy kế tiếp.`
		p.Questions = []Question{{
			ID: "preview", Title: "Anh duyệt giao diện Kiểu 3 của PR 367 để gộp?",
			Options: []Option{
				{ID: "approve", Label: "Duyệt và gộp", Recommended: true},
				{ID: "change", Label: "Cần sửa trước"},
			},
		}}
		_, err := Normalize(p)
		if err == nil || !strings.Contains(err.Error(), "concept_decision_url") {
			t.Fatalf("expected the RC-638 card to be refused for missing concept evidence, got %v", err)
		}
	}
}

func newPageComparison() *UIComparison {
	return &UIComparison{UISurface: UISurface{Route: "/new-page", Role: "owner", Width: 1440}, DraftScreenshot: "draft.png", NewPage: true}
}

func TestPreviewOptionAndAnswer(t *testing.T) {
	card, err := Normalize(Payload{
		Gate: "preview", UIComparison: newPageComparison(), ConceptDecisionURL: "https://example.test/issues/design#owner",
		Questions: []Question{{
			ID: "look", Title: "Approve the appearance?",
			Options: []Option{{ID: "approve", Label: "Duyệt giao diện"}, {ID: "change", Label: "Cần sửa trước"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	card, err = Normalize(card) // The server normalizes the CLI's payload again.
	if err != nil {
		t.Fatal(err)
	}
	options := card.Questions[0].Options
	if len(options) != 3 || options[2].ID != "wrong_concept" || options[2].Label != "Sai hướng" {
		t.Fatalf("expected one fixed choice, got %+v", options)
	}
	if !strings.Contains(RenderQuestion(card), "<https://example.test/issues/design#owner>") {
		t.Fatal("owner decision link missing from the rendered card")
	}
	for _, tc := range []struct{ option, text string }{
		{"approve", "Answered the appearance review only"},
		{"wrong_concept", `Return the proposal to design and ask a new concept question with "gate": "design"`},
	} {
		answers, err := NormalizeAnswers(card, []Answer{{QuestionID: "look", OptionIDs: []string{tc.option}}})
		if err != nil {
			t.Fatal(err)
		}
		if got := RenderAnswer(card, AnswerPayload{Answers: answers}); !strings.Contains(got, tc.text) {
			t.Fatalf("missing answer guidance: %s", got)
		}
	}
	card.ConceptDecisionURL = "javascript:alert(1)"
	if _, err := Normalize(card); err == nil {
		t.Fatal("accepted an unsafe concept decision URL")
	}
}

func TestPreviewConceptDecisionLine(t *testing.T) {
	const link = "https://example.test/decision#owner"
	for _, tc := range []struct {
		name, text, explicit, want string
	}{
		{name: "standalone line", text: "Review the draft.\r\nConcept decision: " + link + "\r\nMore detail.", want: link},
		{name: "unlabelled", text: link},
		{name: "inline", text: "See Concept decision: " + link},
		{name: "unsafe scheme", text: "Concept decision: javascript:alert(1)"},
		{name: "explicit wins", text: "Concept decision: https://example.test/other", explicit: link, want: link},
		{name: "invalid explicit wins", text: "Concept decision: " + link, explicit: "javascript:alert(1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			card, err := Normalize(Payload{
				Gate: "preview", Text: tc.text, ConceptDecisionURL: tc.explicit,
				Questions: []Question{{
					ID: "look", Title: "Approve the appearance?",
					Options: []Option{{ID: "approve", Label: "Approve"}, {ID: "change", Label: "Request changes"}},
				}},
			})
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "Concept decision: <URL>") {
					t.Fatalf("expected an actionable refusal, got %v", err)
				}
				return
			}
			if err != nil || card.ConceptDecisionURL != tc.want {
				t.Fatalf("concept decision URL = %q, error = %v, want %q", card.ConceptDecisionURL, err, tc.want)
			}
		})
	}
}
