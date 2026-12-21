package runpreset

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// Work classifies one logical task. Only routine work may use Eco, and
// protected work may use Deep only. Any other value is refused.
type Work string

const (
	Routine   Work = "routine"
	Standard  Work = "standard"
	Protected Work = "protected"
)

const (
	Available   = "available"
	Unavailable = "unavailable"
	Unsupported = "unsupported"
	Locked      = "locked"
)

var (
	ErrWork   = errors.New("unknown work class")
	ErrPolicy = errors.New("invalid preset policy")
)

type Limits struct {
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	MaxTotalTokens int `json:"max_total_tokens,omitempty"`
}

// Offer is one approved tier of an agent's policy document.
type Offer struct {
	Revision string `json:"revision"`
	Model    string `json:"model"`
	Effort   string `json:"effort"`
	Servers  Change `json:"servers"`
	Limits
}

// Document is one agent's opt-in preset policy as an authorized editor
// stored it. Compare binds it to the caller's workspace and agent.
type Document struct {
	Revision string          `json:"revision"`
	Runtime  string          `json:"runtime_id"`
	Servers  map[string]Mode `json:"servers"`
	Required []string        `json:"required"`
	Base     []Server        `json:"base"`
	Tiers    map[Tier]Offer  `json:"tiers"`
}

// DecodeDocument rejects unknown fields and trailing data.
func DecodeDocument(data []byte) (Document, error) {
	var d Document
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&d) != nil || dec.Decode(&struct{}{}) != io.EOF {
		return Document{}, ErrPolicy
	}
	return d, nil
}

// Cohort identifies the only population whose outcomes may clear Eco.
type Cohort struct {
	Workspace, Agent, Runtime string
	Work                      Work
	Policy, Revision          string
}

// Evidence counts trusted outcomes of one cohort since activation.
// Stopped stays set until an authorized reset.
type Evidence struct {
	Cohort                           Cohort
	FirstDecisions, FirstPassAccepts int
	Accepted, QualityReopens         int
	Stopped                          bool
}

// ecoBlock returns why Eco may not run, or "" when the evidence clears it.
// A first-pass rate below 45% or a reopen rate above 10% stops Eco; equality
// stays eligible. Missing evidence or evidence from another cohort never
// enables Eco. A first-pass accept is also an accepted task.
func ecoBlock(c Cohort, e *Evidence) string {
	switch {
	case e == nil || e.Cohort != c || e.FirstDecisions == 0:
		return "quality_evidence_missing"
	case e.FirstPassAccepts < 0 || e.QualityReopens < 0 || e.FirstPassAccepts > e.FirstDecisions ||
		e.FirstPassAccepts > e.Accepted || e.QualityReopens > e.Accepted:
		return "quality_evidence_invalid"
	case e.Stopped:
		return "quality_stopped"
	case e.FirstPassAccepts*100 < e.FirstDecisions*45:
		return "first_pass_below_floor"
	case e.QualityReopens*10 > e.Accepted:
		return "reopen_above_ceiling"
	}
	return ""
}

func lock(work Work, tier Tier) string {
	switch {
	case work == Protected && tier != Deep:
		return "protected_deep_only"
	case work == Standard && tier == Eco:
		return "routine_only"
	}
	return ""
}

// Option is one tier as this agent's runtime could run it for the given
// work. Servers is set only when the tier's server layer resolves.
type Option struct {
	Tier    Tier     `json:"tier"`
	State   string   `json:"state"`
	Reason  string   `json:"reason,omitempty"`
	Model   string   `json:"model"`
	Effort  string   `json:"effort"`
	Source  string   `json:"source"`
	Servers []Server `json:"servers"`
	Limits  Limits   `json:"limits"`
}

// Compare previews every tier for one agent without selecting any of them.
// supports reports why the trusted runtime catalog cannot run a model and
// effort, or "" when it can.
func Compare(d Document, workspace, agent, runtime string, work Work, eco *Evidence, supports func(model, effort string) string) ([]Option, error) {
	if work != Routine && work != Standard && work != Protected {
		return nil, ErrWork
	}
	p := Policy{workspace, agent, d.Runtime, d.Revision, map[Tier]Compute{}, d.Servers, d.Required}
	for tier, o := range d.Tiers {
		if tier != Eco && tier != Balanced && tier != Deep {
			return nil, ErrPolicy
		}
		p.Allowed[tier] = Compute{o.Revision, o.Model, o.Effort}
	}
	options := make([]Option, 0, 3)
	for _, tier := range []Tier{Eco, Balanced, Deep} {
		o, offered := d.Tiers[tier]
		opt := Option{Tier: tier, State: Unavailable, Model: o.Model, Effort: o.Effort, Source: o.Revision, Limits: o.Limits}
		if !offered {
			opt.Reason = "not_offered"
		} else if opt.Reason = lock(work, tier); opt.Reason != "" {
			opt.State = Locked
		} else if d.Runtime != runtime {
			opt.State, opt.Reason = Unsupported, "runtime_mismatch"
		} else if r, err := Preview(p, Selection{workspace, agent, runtime, d.Revision, tier, o.Revision}, d.Base, o.Servers); err == errSelection {
			opt.Reason = "policy_mismatch"
		} else if err != nil {
			opt.Reason = "server_policy"
		} else if opt.Reason = supports(o.Model, o.Effort); opt.Reason != "" {
			opt.State = Unsupported
		} else if opt.Servers = r.Servers; tier == Eco {
			opt.Reason = ecoBlock(Cohort{workspace, agent, runtime, work, d.Revision, o.Revision}, eco)
		}
		if opt.Reason == "" {
			opt.State = Available
		}
		options = append(options, opt)
	}
	// Eco needs a usable, preauthorized Balanced exit for subsequent work.
	if options[0].State == Available && options[1].State != Available {
		options[0].State, options[0].Reason = Unavailable, "balanced_exit_unavailable"
	}
	return options, nil
}
