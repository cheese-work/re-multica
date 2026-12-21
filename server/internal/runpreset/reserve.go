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
	"complex_authoring": Protected, "security": Protected, "p0": Protected,
	"tier2": Protected, "final_review": Protected,
}

// Classify maps trusted work markers to one class. Any protected marker wins
// and routine needs every marker to be routine. No markers, or an unknown
// one, blocks the work.
func Classify(markers []string) (Work, error) {
	if len(markers) == 0 {
		return "", ErrWork
	}
	work := Routine
	for _, m := range markers {
		switch markerWork[m] {
		case Protected:
			work = Protected
		case Standard:
			if work == Routine {
				work = Standard
			}
		case Routine:
		default:
			return "", ErrWork
		}
	}
	return work, nil
}

// Binding is the tier one logical task reserves, with the cohort whose
// outcomes it counts toward and why it was chosen.
type Binding struct {
	Cohort Cohort
	Option Option
	Reason string
	Canary bool
}

// Bind applies the priority criteria to one task. Protected work takes Deep,
// routine work takes Eco when its cohort evidence clears it and Balanced
// otherwise, and standard work takes Balanced. canary is a separate
// authorization for one Eco run of a cohort with no measured outcome; it
// never overrides failing, stopped or foreign evidence. A tier that is not
// available is refused rather than replaced.
func Bind(d Document, workspace, agent, runtime string, markers []string, eco *Evidence, canary bool, supports func(model, effort string) string) (Binding, error) {
	work, err := Classify(markers)
	if err != nil {
		return Binding{}, err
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
	case canary && options[0].Reason == "quality_evidence_missing" && options[1].State == Available &&
		(eco == nil || eco.Cohort == Cohort{workspace, agent, runtime, work, d.Revision, options[0].Source}):
		b.Option, b.Reason, b.Canary = options[0], "routine_eco_canary", true
		b.Option.State = Available
	default:
		b.Reason = "eco_" + options[0].Reason
	}
	if b.Option.State != Available {
		return Binding{}, fmt.Errorf("%w: %s %s", ErrDenied, b.Option.Tier, b.Option.Reason)
	}
	b.Option.Reason = ""
	b.Cohort = Cohort{workspace, agent, runtime, work, d.Revision, b.Option.Source}
	return b, nil
}
