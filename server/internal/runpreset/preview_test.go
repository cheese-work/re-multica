package runpreset

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestServerJSON(t *testing.T) {
	data, err := json.Marshal(Server{"a", Read})
	if err != nil || string(data) != `{"id":"a","mode":"read"}` {
		t.Fatal(string(data), err)
	}
}

func TestMalformedPolicyIDs(t *testing.T) {
	for _, bad := range []string{" ", " padded", "suffix\t"} {
		for i := range 5 {
			p, s := fixture(), selection()
			switch i {
			case 0:
				p.Workspace, s.Workspace = bad, bad
			case 1:
				p.Agent, s.Agent = bad, bad
			case 2:
				p.Runtime, s.Runtime = bad, bad
			case 3:
				p.Revision, s.ExpectedPolicy = bad, bad
			case 4:
				p.Allowed[Eco], s.Revision = Compute{bad, "small", "low"}, bad
			}
			if _, err := Preview(p, s, []Server{{"a", Read}}); err != errSelection {
				t.Errorf("accepted malformed field %d %q", i, bad)
			}
		}
	}
}

func fixture() Policy {
	return Policy{
		Workspace: "w", Agent: "a", Runtime: "r", Revision: "p1",
		Allowed: map[Tier]Compute{
			Eco:      {"eco-v1", "small", "low"},
			Balanced: {"balanced-v1", "normal", "medium"},
			Deep:     {"deep-v1", "large", "high"},
		},
		Servers:  map[string]Mode{"b": Read, "a": Write, "c": Read},
		Required: []string{"a"},
	}
}

func selection() Selection {
	return Selection{Workspace: "w", Agent: "a", Runtime: "r", ExpectedPolicy: "p1", Tier: Eco, Revision: "eco-v1"}
}

func TestPreview(t *testing.T) {
	p := fixture()
	for tier, compute := range p.Allowed {
		s := selection()
		s.Tier = tier
		s.Revision = compute.Revision
		got, err := Preview(p, s, []Server{{"b", Read}, {"a", Read}})
		if err != nil || got.Compute != compute || got.Selection != s || !reflect.DeepEqual(got.Servers, []Server{{"a", Read}, {"b", Read}}) {
			t.Fatal(got, err)
		}
	}
}

func TestRemovalPreservesUnrelatedBindings(t *testing.T) {
	p := fixture()
	rule := Change{Remove: []string{"b"}}
	for _, other := range []string{"", "c"} {
		base := []Server{{"a", Read}, {"b", Read}}
		if other != "" {
			base = append(base, Server{other, Read})
		}
		before := append([]Server(nil), base...)
		got, err := Preview(p, selection(), base, rule, rule)
		if err != nil || len(got.Servers) != len(base)-1 || got.Servers[0].ID != "a" || other != "" && got.Servers[1].ID != other {
			t.Fatal(got, err)
		}
		got.Servers[0].Mode = Write
		if !reflect.DeepEqual(base, before) {
			t.Fatal("preview mutated agent")
		}
	}
}

func TestExplicitEmpty(t *testing.T) {
	p := fixture()
	p.Required = nil
	got, err := Preview(p, selection(), []Server{{"b", Read}}, Change{Exact: []Server{}})
	if err != nil || got.Servers == nil || len(got.Servers) != 0 {
		t.Fatal(got, err)
	}
}

func TestExactThenDelta(t *testing.T) {
	got, err := Preview(fixture(), selection(), []Server{{"a", Read}}, Change{Exact: []Server{{"a", Read}, {"b", Read}}}, Change{Remove: []string{"b"}, Add: []Server{{"c", Read}}})
	if err != nil || !reflect.DeepEqual(got.Servers, []Server{{"a", Read}, {"c", Read}}) {
		t.Fatal(got, err)
	}
}

func TestFailClosed(t *testing.T) {
	if _, err := Preview(fixture(), selection(), []Server{{"a", Read}, {"a", Write}}); err == nil {
		t.Fatal("duplicate base binding")
	}
	for _, mutate := range []func(*Selection){
		func(s *Selection) { s.Revision = "eco-v0" },
		func(s *Selection) { s.Workspace = "foreign" }, func(s *Selection) { s.Agent = "other" }, func(s *Selection) { s.Runtime = "other" },
		func(s *Selection) { s.Revision = "" }, func(s *Selection) { s.ExpectedPolicy = "stale" }, func(s *Selection) { s.Tier = "unknown" },
	} {
		s := selection()
		mutate(&s)
		if _, err := Preview(fixture(), s, []Server{{"a", Read}}); err == nil {
			t.Fatal("unauthorized preview", s)
		}
	}
	for _, bad := range []Change{
		{Remove: []string{"a"}}, {Exact: []Server{}}, {Add: []Server{{"b", Write}}},
		{Add: []Server{{"b", "invalid"}}}, {Add: []Server{{"unknown", Read}}},
		{Add: []Server{{"b", Read}}, Remove: []string{"b"}}, {Exact: []Server{}, Add: []Server{}},
		{Add: []Server{{"b", Read}, {"b", Read}}}, {Remove: []string{"b", "b"}},
	} {
		if _, err := Preview(fixture(), selection(), []Server{{"a", Read}}, bad, Change{Exact: []Server{{"a", Read}}}); err == nil {
			t.Fatal("invalid layer", bad)
		}
	}
}
