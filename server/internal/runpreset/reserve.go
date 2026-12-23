package runpreset

import (
	"errors"
	"fmt"
)

// ErrDenied means no eligible tier exists for this work on this runtime.
var ErrDenied = errors.New("no eligible preset")

var markerWork = map[string]Work{
	"routing": Routine, "triage": Routine, "hygiene": Routine,
	"authoring": Standard, "implementation": Standard, "review": Standard,
	"complex_authoring": Protected, "security": Protected, "p0": Protected, "tier2": Protected, "final_review": Protected,
}

// Classify maps trusted work markers to one class. Protected wins and routine
// needs every marker routine. No marker, or an unknown one, blocks the work.
func Classify(markers []string) (Work, error) {
	var work Work
	for _, m := range markers {
		w, ok := markerWork[m]
		if !ok {
			return "", ErrWork
		} else if work == "" || w == Protected || w == Standard && work == Routine {
			work = w
		}
	}
	if work == "" {
		return "", ErrWork
	}
	return work, nil
}

// Binding is the tier one task reserves, its outcome cohort and the reason.
type Binding struct {
	Cohort Cohort
	Option Option
	Reason string
	Canary bool
}

// Bind applies the priority criteria: protected work takes Deep, routine work
// Eco when its cohort evidence clears it, else Balanced, and standard work
// Balanced. canary separately authorizes one Eco run of an unmeasured cohort;
// it never overrides failing, stopped, foreign or catalog-denied Eco. An
// unavailable tier is refused, never replaced. A nil supports supports nothing.
func Bind(d Document, workspace, agent, runtime string, markers []string, eco *Evidence, canary bool, supports func(model, effort string) string) (Binding, error) {
	work, err := Classify(markers)
	if err != nil {
		return Binding{}, err
	}
	return BindWork(d, workspace, agent, runtime, work, eco, canary, supports)
}

// BindWork is Bind for an already classified work class.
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
