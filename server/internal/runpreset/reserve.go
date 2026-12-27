package runpreset

import (
	"errors"
	"fmt"
)

// ErrDenied means no eligible tier exists for this work on this runtime.
var ErrDenied = errors.New("no eligible preset")

// Binding is the tier one task reserves, its outcome cohort and the reason.
type Binding struct {
	Cohort Cohort
	Option Option
	Reason string
	Canary bool
}

// BindWork selects a tier for a workflow step work class.
func BindWork(d Document, workspace, agent, runtime string, work Work, eco *Evidence, canary bool, supports func(model, effort string) string) (Binding, error) {
	if supports == nil {
		supports = func(string, string) string { return "catalog_unreported" }
	}
	options, err := Compare(d, workspace, agent, runtime, work, eco, supports)
	if err != nil {
		return Binding{}, err
	}
	b := Binding{Option: options[1], Reason: "standard_balanced"}
	switch {
	case work == Protected:
		b.Option, b.Reason = options[2], "protected_deep_only"
	case work == Standard:
	case options[0].State == Available:
		b.Option, b.Reason = options[0], "routine_eco"
	// Only the evidence check may hold Eco back: a catalog, server or policy
	// denial stays. Bootstrap evidence is absent, or matching, unstopped and zero.
	case canary && options[0].State == Unavailable && options[0].Reason == "quality_evidence_missing" && options[1].State == Available &&
		(eco == nil || *eco == Evidence{Cohort: Cohort{workspace, agent, runtime, work, d.Revision, options[0].Source}}):
		b.Option, b.Reason, b.Canary = options[0], "routine_eco_canary", true
		b.Option.State, b.Option.Reason = Available, ""
	default:
		b.Reason = "eco_" + options[0].Reason
	}
	if b.Option.State != Available {
		return Binding{}, fmt.Errorf("%w: %s %s", ErrDenied, b.Option.Tier, b.Option.Reason)
	}
	b.Cohort = Cohort{workspace, agent, runtime, work, d.Revision, b.Option.Source}
	return b, nil
}
