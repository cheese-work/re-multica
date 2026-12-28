package agentquestion

import "strings"

// Details holds the card-level context a person needs to make the decision.
type Details struct {
	ChangeSummary     string `json:"change_summary,omitempty"`
	WeakPoint         string `json:"weak_point,omitempty"`
	PermissionNeed    string `json:"permission_need,omitempty"`
	PermissionRisk    string `json:"permission_risk,omitempty"`
	WithoutPermission string `json:"without_permission,omitempty"`
}

type DetailField struct {
	Name, Label string
	Value       *string
}

func (d *Details) Fields() []DetailField {
	return []DetailField{
		{"change_summary", "What changes", &d.ChangeSummary},
		{"weak_point", "Weak point", &d.WeakPoint},
		{"permission_need", "Why the permission is needed", &d.PermissionNeed},
		{"permission_risk", "Permission risk", &d.PermissionRisk},
		{"without_permission", "Way forward without the permission", &d.WithoutPermission},
	}
}

func normalizeDetail(name string, value *string, maxRunes int) error {
	*value = strings.TrimSpace(strings.ReplaceAll(*value, "\x00", ""))
	return checkText(name, *value, 0, maxRunes)
}
