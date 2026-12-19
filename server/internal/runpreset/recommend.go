package runpreset

import "time"

// Work is the trusted dispatch classification. Protected work must take
// precedence over routine labels. Never derive this from prompt text.
type Work string

const (
	Routing     Work = "routing"
	Triage      Work = "triage"
	Hygiene     Work = "hygiene"
	Complex     Work = "complex_authoring"
	Security    Work = "security"
	P0          Work = "p0"
	TierTwo     Work = "tier_two"
	FinalReview Work = "final_review"
)

// Limits are whole percentages pinned by the policy revision.
type Limits struct {
	MinFirstPass, MaxReopen uint32
}

// Quality counts distinct logical tasks for one work class and Eco selection.
// Decisions includes failed first submissions. Accepted includes later passes.
// Count each accepted task at most once for quality reopens.
type Quality struct {
	Eco                                      Selection
	Work                                     Work
	From, Until                              time.Time // validity interval [From, Until)
	Decisions, FirstPass, Accepted, Reopened uint32
	Stopped                                  bool
}

type Recommendation struct {
	Selection Selection
	Reason    string
	StopEco   bool
}

// Recommend previews a new reservation only. The caller must persist StopEco
// for this cohort until an authorized reset, recheck at claim and run Preview
// with the selected revision's own layers. Never change an existing attempt.
func Recommend(p Policy, work Work, q Quality, now time.Time) (Recommendation, error) {
	selectTier := func(t Tier) Selection {
		return Selection{p.Workspace, p.Agent, p.Runtime, p.Revision, t, p.Allowed[t].Revision}
	}
	switch work {
	case Complex, Security, P0, TierTwo, FinalReview:
		deep := selectTier(Deep)
		if !p.permits(deep) {
			return Recommendation{}, errSelection
		}
		return Recommendation{deep, "protected_work", false}, nil
	case Routing, Triage, Hygiene:
	default:
		return Recommendation{}, errSelection
	}
	balanced := selectTier(Balanced)
	l := p.Limits
	if !p.permits(balanced) || !p.permits(q.Eco) || q.Eco.Tier != Eco || q.Work != work ||
		q.From.IsZero() || now.Before(q.From) || !now.Before(q.Until) ||
		l.MinFirstPass == 0 || l.MinFirstPass > 100 || l.MaxReopen > 100 ||
		q.FirstPass > q.Accepted || q.Accepted > q.Decisions || q.Reopened > q.Accepted {
		return Recommendation{}, errSelection
	}
	switch {
	case q.Stopped:
		return Recommendation{balanced, "eco_stopped", true}, nil
	case q.Decisions == 0:
		return Recommendation{balanced, "no_decisions", false}, nil
	case 100*uint64(q.FirstPass) < uint64(l.MinFirstPass)*uint64(q.Decisions):
		return Recommendation{balanced, "first_pass", true}, nil
	case 100*uint64(q.Reopened) > uint64(l.MaxReopen)*uint64(q.Accepted):
		return Recommendation{balanced, "reopens", true}, nil
	default:
		return Recommendation{q.Eco, "within_limits", false}, nil
	}
}
