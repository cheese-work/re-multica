package runpreset

import (
	"errors"
	"testing"
)

func TestClassifyLetsProtectedWorkOverrideRoutineLabels(t *testing.T) {
	for _, tc := range []struct {
		markers []string
		want    Work
		err     error
	}{
		{[]string{"triage"}, Routine, nil},
		{[]string{"routing", "hygiene"}, Routine, nil},
		{[]string{"triage", "authoring"}, Standard, nil},
		{[]string{"triage", "security"}, Protected, nil},
		{[]string{"hygiene", "p0"}, Protected, nil},
		{[]string{"final_review", "routing"}, Protected, nil},
		{nil, "", ErrWork},
		{[]string{"triage", "unlabelled"}, "", ErrWork},
		{[]string{"Triage"}, "", ErrWork},
	} {
		got, err := Classify(tc.markers)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("Classify(%v) = %q, %v; want %q, %v", tc.markers, got, err, tc.want, tc.err)
		}
	}
}

func bind(t *testing.T, d Document, markers []string, eco *Evidence, canary bool) (Binding, error) {
	t.Helper()
	return Bind(d, "w", "a", "r", markers, eco, canary, supportsAll)
}

func TestBindFollowsPriorityCriteria(t *testing.T) {
	d := doc(t)
	good := trusted()
	for _, tc := range []struct {
		name    string
		markers []string
		eco     *Evidence
		tier    Tier
		reason  string
	}{
		{"routine with clearing evidence", []string{"triage"}, good, Eco, "routine_eco"},
		{"routine without evidence", []string{"triage"}, nil, Balanced, "eco_quality_evidence_missing"},
		{"standard ignores Eco evidence", []string{"authoring"}, good, Balanced, "standard_balanced"},
		{"protected overrides routine", []string{"triage", "security"}, good, Deep, "protected_deep_only"},
	} {
		got, err := bind(t, d, tc.markers, tc.eco, false)
		if err != nil || got.Option.Tier != tc.tier || got.Reason != tc.reason || got.Option.State != Available || got.Canary {
			t.Errorf("%s: got %+v, %v; want %s/%s", tc.name, got, err, tc.tier, tc.reason)
		}
		want := Cohort{"w", "a", "r", got.Cohort.Work, "p1", got.Option.Source}
		if got.Cohort != want {
			t.Errorf("%s: cohort %+v, want %+v", tc.name, got.Cohort, want)
		}
	}
}

func TestBindNeverFallsBackSilently(t *testing.T) {
	d := doc(t)
	delete(d.Tiers, Deep)
	if _, err := bind(t, d, []string{"p0"}, nil, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("protected work without Deep: %v, want ErrDenied", err)
	}
	d = doc(t)
	delete(d.Tiers, Balanced)
	if _, err := bind(t, d, []string{"triage"}, nil, true); !errors.Is(err, ErrDenied) {
		t.Fatalf("routine work without a Balanced exit, even with a canary: %v, want ErrDenied", err)
	}
	if _, err := bind(t, doc(t), []string{"mystery"}, nil, false); !errors.Is(err, ErrWork) {
		t.Fatalf("unknown work: %v, want ErrWork", err)
	}
	if _, err := Bind(doc(t), "w", "a", "other", []string{"triage"}, nil, false, supportsAll); !errors.Is(err, ErrDenied) {
		t.Fatalf("another runtime: %v, want ErrDenied", err)
	}
}

func TestBindAllowsOnlyAnAuthorizedCanaryWithoutEvidence(t *testing.T) {
	got, err := bind(t, doc(t), []string{"triage"}, nil, true)
	if err != nil || got.Option.Tier != Eco || !got.Canary || got.Reason != "routine_eco_canary" || got.Option.Model != "small" {
		t.Fatalf("canary bootstrap: %+v, %v", got, err)
	}
	foreign := ev(20, 9, 10, 1)
	foreign.Cohort.Agent = "other"
	stopped := trusted()
	stopped.Stopped = true
	for name, eco := range map[string]*Evidence{
		"stopped":                        stopped,
		"below floor":                    ev(20, 8, 10, 1),
		"reopens":                        ev(20, 9, 10, 2),
		"foreign cohort":                 foreign,
		"invalid counts":                 ev(2, 3, 2, 0),
		"already measuring":              ev(1, 1, 1, 0),
		"stopped before any decision":    {Cohort: cohort, Stopped: true},
		"accepted before any decision":   ev(0, 0, 1, 0),
		"reopened before any decision":   ev(0, 0, 0, 1),
		"first pass before any decision": ev(0, 1, 0, 0),
	} {
		got, err := bind(t, doc(t), []string{"triage"}, eco, true)
		if name == "already measuring" {
			// Evidence that clears Eco needs no canary and records none.
			if err != nil || got.Option.Tier != Eco || got.Canary {
				t.Errorf("%s: %+v, %v", name, got, err)
			}
			continue
		}
		if err != nil || got.Option.Tier != Balanced || got.Canary {
			t.Errorf("%s: a canary must not bypass evidence; got %+v, %v", name, got, err)
		}
	}
	if got, err := bind(t, doc(t), []string{"authoring"}, nil, true); err != nil || got.Option.Tier != Balanced || got.Canary {
		t.Fatalf("canary on standard work: %+v, %v", got, err)
	}
	if got, err := bind(t, doc(t), []string{"triage"}, ev(0, 0, 0, 0), true); err != nil || got.Option.Tier != Eco || !got.Canary {
		t.Fatalf("canary with matching, unstopped, all-zero evidence: %+v, %v", got, err)
	}
}

func TestBindCanaryKeepsCatalogDenials(t *testing.T) {
	// A catalog reason that happens to read like missing evidence is still a denial.
	collides := func(model, _ string) string {
		if model == "small" {
			return "quality_evidence_missing"
		}
		return ""
	}
	got, err := Bind(doc(t), "w", "a", "r", []string{"triage"}, nil, true, collides)
	if err != nil || got.Option.Tier != Balanced || got.Canary {
		t.Fatalf("unsupported Eco model with a canary: %+v, %v", got, err)
	}
}

func TestBindFailsClosedWithoutCatalogOrValidPolicy(t *testing.T) {
	if _, err := Bind(doc(t), "w", "a", "r", []string{"authoring"}, nil, false, nil); !errors.Is(err, ErrDenied) {
		t.Fatalf("no catalog: %v, want ErrDenied", err)
	}
	d := doc(t)
	d.Tiers["turbo"] = Offer{}
	if _, err := bind(t, d, []string{"authoring"}, nil, false); !errors.Is(err, ErrPolicy) {
		t.Fatalf("unknown tier: %v, want ErrPolicy", err)
	}
}
