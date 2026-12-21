package runpreset

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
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
	// Launch ceiling for reservations; see CheckLaunch.
	SandboxMax      string `json:"sandbox_max,omitempty"`
	CompactLimitMax int    `json:"auto_compact_limit_max,omitempty"`
}

// DecodeDocument rejects unknown, case-variant and repeated field names at
// every depth, and trailing data. encoding/json alone matches names without
// regard to case and keeps the last of several matching keys.
func DecodeDocument(data []byte) (Document, error) {
	var d Document
	strict := json.NewDecoder(bytes.NewReader(data))
	if checkFields(strict, reflect.TypeFor[Document]()) != nil {
		return Document{}, ErrPolicy
	}
	if _, err := strict.Token(); err != io.EOF {
		return Document{}, ErrPolicy
	}
	if json.Unmarshal(data, &d) != nil {
		return Document{}, ErrPolicy
	}
	return d, nil
}

// checkFields walks one JSON value alongside t. Struct keys must equal a json
// tag exactly; map keys are data. No object may repeat a key.
func checkFields(dec *json.Decoder, t reflect.Type) error {
	tok, err := dec.Token()
	if err != nil || (tok != json.Delim('{') && tok != json.Delim('[')) {
		return err
	}
	if tok == json.Delim('[') {
		for dec.More() {
			if t.Kind() != reflect.Slice || checkFields(dec, t.Elem()) != nil {
				return ErrPolicy
			}
		}
		_, err = dec.Token()
		return err
	}
	fields := map[string]reflect.Type{}
	if t.Kind() == reflect.Struct {
		structFields(t, fields)
	} else if t.Kind() != reflect.Map {
		return ErrPolicy
	}
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		name, _ := key.(string)
		next, known := fields[name], t.Kind() == reflect.Map
		if known {
			next = t.Elem()
		}
		if err != nil || seen[name] || (next == nil && !known) || checkFields(dec, next) != nil {
			return ErrPolicy
		}
		seen[name] = true
	}
	_, err = dec.Token()
	return err
}

func structFields(t reflect.Type, out map[string]reflect.Type) {
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous && name == "" {
			structFields(f.Type, out)
		} else if name != "" && name != "-" {
			out[name] = f.Type
		}
	}
}

// Cohort identifies the only population whose outcomes may clear Eco.
type Cohort struct {
	Workspace, Agent, Runtime string
	Work                      Work
	Policy, Revision          string
}

// Key is the cohort's single storage key.
func (c Cohort) Key() string {
	return strings.Join([]string{c.Workspace, c.Agent, c.Runtime, string(c.Work), c.Policy, c.Revision}, "|")
}

// Evidence counts trusted outcomes of one cohort since activation.
// Stopped stays set until an authorized reset. Untrusted counts outcomes
// whose recorder lost the authority to record them.
type Evidence struct {
	Cohort                           Cohort
	FirstDecisions, FirstPassAccepts int
	Accepted, QualityReopens         int
	Untrusted                        int
	Stopped                          bool
}

// Trip reports a first-pass rate below 45% or a reopen rate above 10%, or "".
// Equality stays within.
func (e Evidence) Trip() string {
	switch {
	case e.FirstPassAccepts*100 < e.FirstDecisions*45:
		return "first_pass_below_floor"
	case e.QualityReopens*10 > e.Accepted:
		return "reopen_above_ceiling"
	}
	return ""
}

// EcoBlock returns why Eco may not run, or "" when the evidence clears it:
// see Trip. Missing or untrusted evidence, or evidence from another cohort,
// never enables Eco. A first-pass accept is also an accepted task, and every
// accepted task had a first decision.
func EcoBlock(c Cohort, e *Evidence) string {
	switch {
	case e == nil || e.Cohort != c || e.FirstDecisions == 0:
		return "quality_evidence_missing"
	case e.FirstPassAccepts < 0 || e.QualityReopens < 0 || e.FirstPassAccepts > e.FirstDecisions ||
		e.FirstPassAccepts > e.Accepted || e.Accepted > e.FirstDecisions || e.QualityReopens > e.Accepted:
		return "quality_evidence_invalid"
	case e.Untrusted != 0:
		return "quality_evidence_untrusted"
	case e.Stopped:
		return "quality_stopped"
	}
	return e.Trip()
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
		if (tier != Eco && tier != Balanced && tier != Deep) || o.TimeoutSeconds < 0 || o.MaxTotalTokens < 0 {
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
			opt.Reason = EcoBlock(Cohort{workspace, agent, runtime, work, d.Revision, o.Revision}, eco)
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
