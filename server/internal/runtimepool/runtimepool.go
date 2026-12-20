// Package runtimepool picks one runtime for an agent that an operator has
// backed with a pool of runtimes (RC-181). It is pure: callers load the
// candidates and decide what to do with the decision. Stage 1 is inert —
// nothing on the enqueue or claim path calls it yet, so a pooled agent still
// runs only on its bound runtime.
package runtimepool

import (
	"bytes"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Candidate is one runtime an operator granted to an agent's pool, with the
// liveness and load the server observed for it.
type Candidate struct {
	RuntimeID     pgtype.UUID
	Provider      string
	Online        bool
	LastSeen      time.Time
	MaxConcurrent int // 0 means the runtime has no concurrency cap
	Active        int
	// Granted are the operator-approved tags. role:* tags count on grant
	// alone; has:* tags also need a matching daemon observation.
	Granted []string
	// Exclusive, when set, limits the runtime to requests that require at
	// least one of these tags, so it never serves general fallback.
	Exclusive []string
	// Observed are probe tags the runtime's daemon reported. They grant
	// nothing on their own.
	Observed []string
}

// Request describes one new task. Require tags are all mandatory.
type Request struct {
	Home       pgtype.UUID // the agent's bound runtime
	Provider   string      // the home runtime's provider; peers must match
	Require    []string
	Now        time.Time
	StaleAfter time.Duration // heartbeat age after which a runtime is offline
}

// Decision is the selected runtime and why it was chosen over home.
type Decision struct {
	RuntimeID pgtype.UUID
	Reason    string
}

const (
	ReasonHome           = "home"
	ReasonPreferredRole  = "preferred_role"
	ReasonHomeOffline    = "failover_home_offline"
	ReasonHomeFull       = "failover_home_full"
	ReasonHomeIneligible = "failover_home_ineligible"

	preferredRole = "role:fast"
)

var (
	// ErrNoEligibleRuntime means the task must hold: no granted runtime is
	// online, has a free slot and satisfies every requirement.
	ErrNoEligibleRuntime = errors.New("runtimepool: no eligible runtime")
	ErrInvalidTag        = errors.New("runtimepool: invalid capability tag")

	tagPattern = regexp.MustCompile(`^(role|has):[a-z0-9][a-z0-9-]*$`)
)

// Select returns the best eligible runtime for req, or ErrNoEligibleRuntime.
// Ranking: the preferred role (only when the request names no requirement),
// then home, then the larger free slot fraction, then the lower runtime ID.
func Select(cands []Candidate, req Request) (Decision, error) {
	for _, tag := range req.Require {
		if !tagPattern.MatchString(tag) {
			return Decision{}, ErrInvalidTag
		}
	}
	var best *Candidate
	for i := range cands {
		c := &cands[i]
		if !capable(c, req) || !available(c, req) || !hasSlot(c) {
			continue
		}
		if best == nil || better(c, best, req) {
			best = c
		}
	}
	if best == nil {
		return Decision{}, ErrNoEligibleRuntime
	}
	return Decision{RuntimeID: best.RuntimeID, Reason: reason(cands, best, req)}, nil
}

func capable(c *Candidate, req Request) bool {
	if c.Provider != req.Provider {
		return false
	}
	for _, tag := range req.Require {
		if !slices.Contains(c.Granted, tag) {
			return false
		}
		if strings.HasPrefix(tag, "has:") && !slices.Contains(c.Observed, tag) {
			return false
		}
	}
	if len(c.Exclusive) > 0 && !slices.ContainsFunc(c.Exclusive, func(tag string) bool {
		return slices.Contains(req.Require, tag)
	}) {
		return false
	}
	return true
}

func available(c *Candidate, req Request) bool {
	return c.Online && req.Now.Sub(c.LastSeen) <= req.StaleAfter
}

func hasSlot(c *Candidate) bool {
	return c.MaxConcurrent == 0 || c.Active < c.MaxConcurrent
}

func freeFraction(c *Candidate) float64 {
	if c.MaxConcurrent == 0 {
		return 1
	}
	return float64(c.MaxConcurrent-c.Active) / float64(c.MaxConcurrent)
}

func better(a, b *Candidate, req Request) bool {
	if len(req.Require) == 0 {
		if pa, pb := slices.Contains(a.Granted, preferredRole), slices.Contains(b.Granted, preferredRole); pa != pb {
			return pa
		}
	}
	if ha, hb := a.RuntimeID == req.Home, b.RuntimeID == req.Home; ha != hb {
		return ha
	}
	if fa, fb := freeFraction(a), freeFraction(b); fa != fb {
		return fa > fb
	}
	return bytes.Compare(a.RuntimeID.Bytes[:], b.RuntimeID.Bytes[:]) < 0
}

func reason(cands []Candidate, chosen *Candidate, req Request) string {
	if chosen.RuntimeID == req.Home {
		return ReasonHome
	}
	for i := range cands {
		home := &cands[i]
		if home.RuntimeID != req.Home {
			continue
		}
		switch {
		case !capable(home, req):
			return ReasonHomeIneligible
		case !available(home, req):
			return ReasonHomeOffline
		case !hasSlot(home):
			return ReasonHomeFull
		default:
			return ReasonPreferredRole
		}
	}
	return ReasonHomeIneligible
}
