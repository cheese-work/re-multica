package agentquestion

import (
	"github.com/multica-ai/multica/server/internal/transitiongate"
	"testing"
)

func TestQuestionGuardObservation(t *testing.T) {
	for _, gate := range append([]string{""}, Gates...) {
		for _, recommended := range []bool{false, true} {
			p, err := Normalize(Payload{Gate: gate, UIComparison: newPageComparison(), ConceptDecisionURL: "https://example.test/issues/design", ReviewCandidate: true, Questions: []Question{{ID: "q", Title: "Choose", Options: []Option{{ID: "a", Label: "A", Recommended: recommended}, {ID: "b", Label: "B"}}}}})
			if err != nil {
				t.Fatal(err)
			}
			want := gate == "" && recommended
			if p.ReviewCandidate != want {
				t.Fatalf("gate=%q recommended=%v candidate=%v want=%v", gate, recommended, p.ReviewCandidate, want)
			}
		}
	}
	for _, gate := range []string{"secrets", "unclear_request"} {
		if _, err := Normalize(Payload{Gate: gate, Questions: []Question{{ID: "q", Title: "Choose", Options: []Option{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}}}}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQuestionGuardExplicitDecisionRoute(t *testing.T) {
	for _, kind := range []transitiongate.DecisionKind{"gate1_design", "gate2_preview", "risk"} {
		p, err := Normalize(Payload{DecisionKind: kind, UIComparison: newPageComparison(), ConceptDecisionURL: "https://example.test/issues/design", ReviewCandidate: true, Questions: []Question{{ID: "q", Title: "Choose", Options: []Option{{ID: "a", Label: "A", Recommended: true}, {ID: "b", Label: "B"}}}}})
		if err != nil {
			t.Fatal(err)
		}
		if p.ReviewCandidate {
			t.Fatalf("explicit decision %s flagged", kind)
		}
	}
}

func TestQuestionGuardMixedCard(t *testing.T) {
	p := Payload{Questions: []Question{
		{ID: "first", Title: "Choose", Options: []Option{{ID: "a", Label: "A"}, {ID: "b", Label: "B"}}},
		{ID: "second", Title: "Choose", Options: []Option{{ID: "a", Label: "A", Recommended: true}, {ID: "b", Label: "B"}}},
	}}
	got, err := Normalize(p)
	if err != nil {
		t.Fatal(err)
	}
	if !got.ReviewCandidate {
		t.Fatal("recommendation in second question missed")
	}
}
