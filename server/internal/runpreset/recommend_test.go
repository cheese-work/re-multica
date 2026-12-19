package runpreset

import (
	"testing"
	"time"
)

func TestRecommend(t *testing.T) {
	now := time.Unix(500, 0)
	p := fixture()
	p.Limits = Limits{MinFirstPass: 45, MaxReopen: 10}
	q := Quality{Eco: selection(), Work: Routing, From: now, Until: now.Add(time.Minute),
		Decisions: 20, FirstPass: 9, Accepted: 10, Reopened: 1}
	check := func(work Work, data Quality, want Tier, stop bool) {
		t.Helper()
		got, err := Recommend(p, work, data, now)
		if want == "" {
			if err == nil || got != (Recommendation{}) {
				t.Fatalf("expected refusal, got %+v", got)
			}
			return
		}
		s := selection()
		s.Tier, s.Revision = want, p.Allowed[want].Revision
		if err != nil || got.Selection != s || got.StopEco != stop || got.Reason == "" {
			t.Fatalf("work %q, data %+v, want %q stop %t, got %+v %v", work, data, want, stop, got, err)
		}
	}
	for _, w := range []Work{Routing, Triage, Hygiene} {
		data := q
		data.Work = w
		check(w, data, Eco, false)
		data.Decisions++
		check(w, data, Balanced, true)
		data.Decisions--
		data.Reopened++
		check(w, data, Balanced, true)
	}
	for _, w := range []Work{Complex, Security, P0, TierTwo, FinalReview} {
		check(w, q, Deep, false)
	}
	check("mixed", q, "", false)
	healthy := q
	healthy.FirstPass, healthy.Reopened = 10, 0
	check(Routing, healthy, Eco, false)
	large := q
	large.Decisions, large.FirstPass = 4_000_000_000, 1_800_000_000
	large.Accepted, large.Reopened = 2_000_000_000, 200_000_000
	check(Routing, large, Eco, false)
	large.Reopened++
	check(Routing, large, Balanced, true)
	large.Reopened, large.FirstPass = 0, large.FirstPass-1
	check(Routing, large, Balanced, true)
	check(Triage, q, "", false)
	check(Routing, Quality{}, "", false)
	for _, change := range []func(*Quality){
		func(x *Quality) { x.Eco.Agent = "other" },
		func(x *Quality) { x.Eco.Workspace = "other" },
		func(x *Quality) { x.Eco.Runtime = "other" },
		func(x *Quality) { x.Eco.Tier = Balanced },
		func(x *Quality) { x.Eco.Revision = "old" },
		func(x *Quality) { x.Eco.ExpectedPolicy = "old" },
		func(x *Quality) { x.Until = now },
		func(x *Quality) { x.From = now.Add(time.Second) },
		func(x *Quality) { x.From = time.Time{} },
		func(x *Quality) { x.Decisions = 9 },
		func(x *Quality) { x.FirstPass = 11 },
		func(x *Quality) { x.Reopened = 11 },
	} {
		data := q
		change(&data)
		check(Routing, data, "", false)
	}
	data := q
	data.Stopped = true
	check(Routing, data, Balanced, true)
	data = Quality{Work: Routing, Eco: q.Eco, From: q.From, Until: q.Until}
	check(Routing, data, Balanced, false)
	data.Decisions = 1
	check(Routing, data, Balanced, true)
	p.Limits = Limits{}
	check(Routing, q, "", false)
	p.Limits = Limits{45, 101}
	check(Routing, q, "", false)
	p.Limits = Limits{50, 10}
	check(Routing, q, Balanced, true)
	p.Limits = Limits{45, 10}
	delete(p.Allowed, Balanced)
	check(Routing, q, "", false)
	delete(p.Allowed, Deep)
	check(Security, q, "", false)
}
