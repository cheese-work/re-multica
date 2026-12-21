package runpreset

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const docJSON = `{
  "revision": "p1", "runtime_id": "r",
  "servers": {"a": "write", "b": "read", "c": "read"}, "required": ["a"],
  "base": [{"id": "a", "mode": "read"}, {"id": "b", "mode": "read"}],
  "tiers": {
    "eco": {"revision": "eco-v1", "model": "small", "effort": "low",
            "servers": {"-remove": ["b"]}, "timeout_seconds": 300},
    "balanced": {"revision": "balanced-v1", "model": "normal", "effort": "medium",
                 "servers": {"+add": [{"id": "c", "mode": "read"}]}, "max_total_tokens": 120000},
    "deep": {"revision": "deep-v1", "model": "large", "effort": "high",
             "servers": {"exact": [{"id": "a", "mode": "write"}]}}
  }
}`

func doc(t *testing.T) Document {
	t.Helper()
	d, err := DecodeDocument([]byte(docJSON))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func supportsAll(string, string) string { return "" }

// cohort is the only population whose outcomes may clear Eco in these tests.
var cohort = Cohort{Workspace: "w", Agent: "a", Runtime: "r", Work: Routine, Policy: "p1", Revision: "eco-v1"}

func ev(decisions, firstPass, accepted, reopens int) *Evidence {
	return &Evidence{Cohort: cohort, FirstDecisions: decisions, FirstPassAccepts: firstPass, Accepted: accepted, QualityReopens: reopens}
}

func trusted() *Evidence { return ev(20, 9, 10, 1) }

func states(opts []Option) string {
	var out []string
	for _, o := range opts {
		out = append(out, string(o.Tier)+":"+o.State+":"+o.Reason)
	}
	return strings.Join(out, " ")
}

func TestCompareResolvesEveryServerOperatorPerTier(t *testing.T) {
	opts, err := Compare(doc(t), "w", "a", "r", Routine, trusted(), supportsAll)
	if err != nil {
		t.Fatal(err)
	}
	want := []Option{
		{Tier: Eco, State: Available, Model: "small", Effort: "low", Source: "eco-v1",
			Servers: []Server{{"a", Read}}, Limits: Limits{TimeoutSeconds: 300}},
		{Tier: Balanced, State: Available, Model: "normal", Effort: "medium", Source: "balanced-v1",
			Servers: []Server{{"a", Read}, {"b", Read}, {"c", Read}}, Limits: Limits{MaxTotalTokens: 120000}},
		{Tier: Deep, State: Available, Model: "large", Effort: "high", Source: "deep-v1",
			Servers: []Server{{"a", Write}}},
	}
	if !reflect.DeepEqual(opts, want) {
		t.Fatalf("got %+v", opts)
	}
}

func TestCompareLocksByWorkClass(t *testing.T) {
	for work, want := range map[Work]string{
		Routine:   "eco:available: balanced:available: deep:available:",
		Standard:  "eco:locked:routine_only balanced:available: deep:available:",
		Protected: "eco:locked:protected_deep_only balanced:locked:protected_deep_only deep:available:",
	} {
		opts, err := Compare(doc(t), "w", "a", "r", work, trusted(), supportsAll)
		if err != nil || states(opts) != want {
			t.Errorf("%s: %s %v", work, states(opts), err)
		}
	}
	for _, bad := range []Work{"", "Routine", "unknown", " routine"} {
		if _, err := Compare(doc(t), "w", "a", "r", bad, trusted(), supportsAll); err != ErrWork {
			t.Errorf("accepted work %q", bad)
		}
	}
}

func TestEcoQualityBoundaries(t *testing.T) {
	cases := []struct {
		name string
		e    *Evidence
		want string
	}{
		{"missing", nil, "quality_evidence_missing"},
		{"no decisions yet", ev(0, 0, 0, 0), "quality_evidence_missing"},
		{"stopped", &Evidence{Cohort: cohort, FirstDecisions: 20, FirstPassAccepts: 20, Accepted: 20, Stopped: true}, "quality_stopped"},
		{"untrusted recorder", &Evidence{Cohort: cohort, FirstDecisions: 20, FirstPassAccepts: 20, Accepted: 20, Untrusted: 1}, "quality_evidence_untrusted"},
		{"first pass equal to 45%", ev(20, 9, 10, 0), ""},
		{"first pass below 45%", ev(200, 89, 100, 0), "first_pass_below_floor"},
		{"reopen equal to 10%", ev(10, 10, 10, 1), ""},
		{"reopen above 10%", ev(100, 100, 100, 11), "reopen_above_ceiling"},
		{"negative", ev(10, 10, 10, -1), "quality_evidence_invalid"},
		{"accepts exceed decisions", ev(1, 2, 2, 0), "quality_evidence_invalid"},
		{"first-pass accept without an accepted task", ev(1, 1, 0, 0), "quality_evidence_invalid"},
		{"reopens exceed accepted", ev(1, 1, 1, 2), "quality_evidence_invalid"},
		{"reopen above 10% of nine accepted", ev(9, 9, 9, 1), "reopen_above_ceiling"},
		// Inflating accepted past first decisions must not dilute reopens.
		{"accepted exceed decisions", ev(9, 9, 10, 1), "quality_evidence_invalid"},
	}
	for _, c := range cases {
		opts, err := Compare(doc(t), "w", "a", "r", Routine, c.e, supportsAll)
		if err != nil {
			t.Fatal(err)
		}
		eco := opts[0]
		if c.e != nil && c.e.FirstDecisions > 0 && c.e.Untrusted == 0 && !c.e.Stopped && !strings.HasPrefix(c.want, "quality_") && c.e.Trip() != c.want {
			t.Errorf("%s: Trip = %q, want %q", c.name, c.e.Trip(), c.want)
		}
		if eco.Reason != c.want || (c.want == "") != (eco.State == Available) {
			t.Errorf("%s: %s %s", c.name, eco.State, eco.Reason)
		}
		if opts[1].State != Available {
			t.Errorf("%s: Balanced must stay the routine exit, got %s", c.name, opts[1].State)
		}
	}
}

// Outcomes from any other workspace, agent, runtime, work class, policy or
// Eco revision never clear Eco, even when they would pass the floor.
func TestEcoEvidenceMustMatchItsCohort(t *testing.T) {
	for _, change := range []func(*Cohort){
		func(c *Cohort) { c.Workspace = "other" },
		func(c *Cohort) { c.Agent = "other" },
		func(c *Cohort) { c.Runtime = "other" },
		func(c *Cohort) { c.Work = Standard },
		func(c *Cohort) { c.Policy = "p0" },
		func(c *Cohort) { c.Revision = "eco-v0" },
	} {
		e := ev(20, 20, 20, 0)
		change(&e.Cohort)
		opts, err := Compare(doc(t), "w", "a", "r", Routine, e, supportsAll)
		if err != nil || opts[0].State != Unavailable || opts[0].Reason != "quality_evidence_missing" {
			t.Errorf("%+v: %s", e.Cohort, states(opts))
		}
	}
}

func TestCompareRuntimeAndCatalogFailClosed(t *testing.T) {
	opts, _ := Compare(doc(t), "w", "a", "other", Routine, trusted(), supportsAll)
	if states(opts) != "eco:unsupported:runtime_mismatch balanced:unsupported:runtime_mismatch deep:unsupported:runtime_mismatch" {
		t.Error(states(opts))
	}
	support := func(model, effort string) string {
		if model == "large" {
			return "model_unsupported"
		}
		if effort == "medium" {
			return "effort_unsupported"
		}
		return ""
	}
	opts, _ = Compare(doc(t), "w", "a", "r", Routine, trusted(), support)
	if states(opts) != "eco:unavailable:balanced_exit_unavailable balanced:unsupported:effort_unsupported deep:unsupported:model_unsupported" {
		t.Error(states(opts))
	}
	if opts[2].Model != "large" || opts[2].Servers != nil {
		t.Errorf("unsupported tier must still show its settings but no servers: %+v", opts[2])
	}
}

func TestCompareForeignOrInvalidPolicy(t *testing.T) {
	// The handler reads the document from the agent's own workspace, so a
	// foreign tenant never reaches Compare. Malformed identifiers fail closed.
	for _, bad := range []func(*Document){
		func(d *Document) { d.Revision = " p1" },
		func(d *Document) { d.Tiers[Eco], d.Tiers[Balanced], d.Tiers[Deep] = Offer{}, Offer{}, Offer{} },
	} {
		d := doc(t)
		bad(&d)
		opts, _ := Compare(d, "w", "a", "r", Routine, trusted(), supportsAll)
		if states(opts) != "eco:unavailable:policy_mismatch balanced:unavailable:policy_mismatch deep:unavailable:policy_mismatch" {
			t.Error(states(opts))
		}
	}
	d := doc(t)
	delete(d.Tiers, Balanced)
	d.Tiers[Deep] = Offer{Revision: "deep-v1", Model: "large", Effort: "high", Servers: Change{Remove: []string{"a"}}}
	opts, _ := Compare(d, "w", "a", "r", Routine, trusted(), supportsAll)
	if states(opts) != "eco:unavailable:balanced_exit_unavailable balanced:unavailable:not_offered deep:unavailable:server_policy" {
		t.Error(states(opts))
	}
	d.Tiers["turbo"] = Offer{Revision: "x", Model: "m", Effort: "e"}
	if _, err := Compare(d, "w", "a", "r", Routine, trusted(), supportsAll); err != ErrPolicy {
		t.Error("accepted an unknown tier", err)
	}
}

// A negative limit is never a usable tier, so it cannot serve as Eco's exit.
func TestCompareRejectsNegativeLimits(t *testing.T) {
	for _, l := range []Limits{{TimeoutSeconds: -1}, {MaxTotalTokens: -1}} {
		for _, tier := range []Tier{Eco, Balanced, Deep} {
			d := doc(t)
			o := d.Tiers[tier]
			o.Limits = l
			d.Tiers[tier] = o
			if opts, err := Compare(d, "w", "a", "r", Routine, trusted(), supportsAll); err != ErrPolicy {
				t.Errorf("%s %+v: %s %v", tier, l, states(opts), err)
			}
		}
	}
}

// JSONB keeps case-variant keys such as max_total_tokens and MAX_TOTAL_TOKENS
// as distinct entries, and encoding/json would fold both onto one field.
// Field names must match exactly and appear once at every depth.
func TestDecodeDocumentRequiresExactUniqueFieldNames(t *testing.T) {
	tier := func(extra string) string {
		return `{"revision":"p1","runtime_id":"r","tiers":{"balanced":{"revision":"b","model":"m","effort":"low"` + extra + `}}}`
	}
	for _, bad := range []string{
		tier(`,"max_total_tokens":120000,"MAX_TOTAL_TOKENS":300000`),
		tier(`,"MAX_TOTAL_TOKENS":300000`),
		tier(`,"Model":"big"`),
		tier(`,"timeout_seconds":1,"timeout_seconds":2`),
		tier(`,"servers":{"+add":[{"id":"a","mode":"read"}],"+add":[]}`),
		tier(`,"servers":{"+add":[{"id":"a","ID":"b","mode":"read"}]}`),
		`{"Revision":"p1","runtime_id":"r","tiers":{}}`,
		`{"revision":"p1","revision":"p2","runtime_id":"r","tiers":{}}`,
		`{"revision":"p1","runtime_id":"r","tiers":{"eco":{},"eco":{}}}`,
		`{"revision":"p1","runtime_id":"r","servers":{"a":"read","a":"write"},"tiers":{}}`,
		`{"revision":"p1","runtime_id":"r","required":{"a":"b"},"tiers":{}}`,
		`{"revision":"p1","runtime_id":"r","tiers":[]}`,
	} {
		if _, err := DecodeDocument([]byte(bad)); err != ErrPolicy {
			t.Errorf("accepted %s: %v", bad, err)
		}
	}
	// Map keys are data, not field names: distinct server IDs may differ by case.
	ok := `{"revision":"p1","runtime_id":"r","servers":{"a":"read","A":"read"},"tiers":{"eco":{"revision":"e","model":"m","effort":"low","max_total_tokens":1}}}`
	if d, err := DecodeDocument([]byte(ok)); err != nil || len(d.Servers) != 2 || d.Tiers[Eco].MaxTotalTokens != 1 {
		t.Errorf("rejected a valid document: %+v %v", d, err)
	}
}

func TestDecodeDocumentRejectsUnknownFields(t *testing.T) {
	for _, bad := range []string{
		`{"revision":"p1","runtime_id":"r","tiers":{},"budget":1}`,
		`{"revision":"p1","runtime_id":"r","tiers":{"eco":{"revision":"e","model":"m","effort":"low","modle":"x"}}}`,
		`{"revision":"p1","runtime_id":"r","tiers":{}} {}`,
		`[]`,
	} {
		if _, err := DecodeDocument([]byte(bad)); err != ErrPolicy {
			t.Errorf("accepted %s: %v", bad, err)
		}
	}
}

func TestOptionJSONUsesSnakeCase(t *testing.T) {
	data, _ := json.Marshal(Option{Tier: Eco, State: Locked, Reason: "routine_only", Limits: Limits{TimeoutSeconds: 1}})
	want := `{"tier":"eco","state":"locked","reason":"routine_only","model":"","effort":"","source":"","servers":null,"limits":{"timeout_seconds":1}}`
	if string(data) != want {
		t.Fatal(string(data))
	}
}
