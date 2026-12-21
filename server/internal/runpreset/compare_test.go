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

func trusted() *Evidence {
	return &Evidence{Revision: "eco-v1", FirstDecisions: 20, FirstPassAccepts: 9, Accepted: 10, QualityReopens: 1}
}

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
		{"stale revision", &Evidence{Revision: "eco-v0", FirstDecisions: 20, FirstPassAccepts: 20, Accepted: 20}, "quality_evidence_missing"},
		{"no decisions yet", &Evidence{Revision: "eco-v1"}, "quality_evidence_missing"},
		{"stopped", &Evidence{Revision: "eco-v1", FirstDecisions: 20, FirstPassAccepts: 20, Accepted: 20, Stopped: true}, "quality_stopped"},
		{"first pass equal to 45%", &Evidence{Revision: "eco-v1", FirstDecisions: 20, FirstPassAccepts: 9, Accepted: 10}, ""},
		{"first pass below 45%", &Evidence{Revision: "eco-v1", FirstDecisions: 200, FirstPassAccepts: 89, Accepted: 10}, "first_pass_below_floor"},
		{"reopen equal to 10%", &Evidence{Revision: "eco-v1", FirstDecisions: 10, FirstPassAccepts: 10, Accepted: 10, QualityReopens: 1}, ""},
		{"reopen above 10%", &Evidence{Revision: "eco-v1", FirstDecisions: 100, FirstPassAccepts: 100, Accepted: 100, QualityReopens: 11}, "reopen_above_ceiling"},
		{"negative", &Evidence{Revision: "eco-v1", FirstDecisions: 10, FirstPassAccepts: 10, Accepted: 10, QualityReopens: -1}, "quality_evidence_invalid"},
		{"accepts exceed decisions", &Evidence{Revision: "eco-v1", FirstDecisions: 1, FirstPassAccepts: 2, Accepted: 2}, "quality_evidence_invalid"},
		{"reopens exceed accepted", &Evidence{Revision: "eco-v1", FirstDecisions: 1, FirstPassAccepts: 1, Accepted: 1, QualityReopens: 2}, "quality_evidence_invalid"},
	}
	for _, c := range cases {
		opts, err := Compare(doc(t), "w", "a", "r", Routine, c.e, supportsAll)
		if err != nil {
			t.Fatal(err)
		}
		eco := opts[0]
		if eco.Reason != c.want || (c.want == "") != (eco.State == Available) {
			t.Errorf("%s: %s %s", c.name, eco.State, eco.Reason)
		}
		if opts[1].State != Available {
			t.Errorf("%s: Balanced must stay the routine exit, got %s", c.name, opts[1].State)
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
	if states(opts) != "eco:available: balanced:unsupported:effort_unsupported deep:unsupported:model_unsupported" {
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
	if states(opts) != "eco:available: balanced:unavailable:not_offered deep:unavailable:server_policy" {
		t.Error(states(opts))
	}
	d.Tiers["turbo"] = Offer{Revision: "x", Model: "m", Effort: "e"}
	if _, err := Compare(d, "w", "a", "r", Routine, trusted(), supportsAll); err != ErrPolicy {
		t.Error("accepted an unknown tier", err)
	}
}

// Settings are stored as JSONB, which keeps one value per key, so duplicate
// keys cannot reach the decoder. Duplicate server IDs are rejected by apply.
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
