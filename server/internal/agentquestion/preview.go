package agentquestion

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

const WrongConceptOptionID = "wrong_concept"

var wrongConceptOption = Option{
	ID:          WrongConceptOptionID,
	Label:       "Sai hướng",
	Description: "Dừng phần việc này và quay lại chốt hướng thiết kế.",
}

func (p Payload) IsPreview() bool {
	return p.Gate == "preview" || p.DecisionKind == "gate2_preview"
}

func (p Payload) validatePreview() error {
	raw := p.ConceptDecisionURL
	if !p.IsPreview() && raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil ||
		(u.Scheme != "https" && u.Scheme != "http") ||
		strings.ContainsAny(raw, "<>") || strings.ContainsFunc(raw, unicode.IsSpace) || len(raw) > 2048 {
		return errors.New("concept_decision_url: link to the owner's concept decision using an HTTP(S) URL. With an older CLI, put a standalone line in the card text: Concept decision: <URL>. If the owner has not decided the concept, ask with gate=design before coding")
	}
	return nil
}

// RejectsConcept uses the reserved choice on preview cards. Older cards and
// ordinary questions may have used the same option ID for their own purposes.
func (p Payload) RejectsConcept(answers []Answer) bool {
	return p.IsPreview() && p.ConceptDecisionURL != "" && slices.ContainsFunc(answers, func(a Answer) bool {
		return slices.Contains(a.OptionIDs, WrongConceptOptionID)
	})
}
