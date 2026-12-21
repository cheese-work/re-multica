package runtimepool

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

var now = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)

func id(b byte) pgtype.UUID { return pgtype.UUID{Bytes: [16]byte{15: b}, Valid: true} }

// Fixture pool: a fast general host (home), a build host with docker probed,
// a deploy-only host that is exclusive to deploy work, and a macOS host that is
// exclusive to macOS builds.
var (
	fast   = id(1)
	build  = id(2)
	deploy = id(3)
	macos  = id(4)
)

func pool() []Candidate {
	return []Candidate{
		{RuntimeID: fast, Provider: "claude", Online: true, LastSeen: now, MaxConcurrent: 2, Granted: []string{"role:fast"}},
		{RuntimeID: build, Provider: "claude", Online: true, LastSeen: now, MaxConcurrent: 4, Granted: []string{"role:build", "has:docker"}, Observed: []string{"has:docker"}},
		{RuntimeID: deploy, Provider: "claude", Online: true, LastSeen: now, MaxConcurrent: 1, Granted: []string{"role:deploy"}, Exclusive: []string{"role:deploy"}},
		{RuntimeID: macos, Provider: "claude", Online: true, LastSeen: now, MaxConcurrent: 1, Granted: []string{"role:build", "has:macos"}, Observed: []string{"has:macos"}, Exclusive: []string{"has:macos"}},
	}
}

func req(require ...string) Request {
	return Request{Home: fast, Provider: "claude", Require: require, Now: now, StaleAfter: 150 * time.Second}
}

func mustSelect(t *testing.T, cands []Candidate, r Request) Decision {
	t.Helper()
	d, err := Select(cands, r)
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	return d
}

func TestSelectKeepsHealthyHome(t *testing.T) {
	d := mustSelect(t, pool(), req())
	if d.RuntimeID != fast || d.Reason != ReasonHome {
		t.Fatalf("got %v %q, want home runtime with reason %q", d.RuntimeID, d.Reason, ReasonHome)
	}
}

func TestSelectMatchesRequiredCapability(t *testing.T) {
	d := mustSelect(t, pool(), req("role:build", "has:docker"))
	if d.RuntimeID != build {
		t.Fatalf("build+docker task went to %v, want the build host", d.RuntimeID)
	}
}

func TestSelectIgnoresGrantedButUnobservedProbe(t *testing.T) {
	c := pool()
	c[1].Observed = nil // docker granted by the operator but never probed
	if _, err := Select(c, req("role:build", "has:docker")); !errors.Is(err, ErrNoEligibleRuntime) {
		t.Fatalf("err = %v, want ErrNoEligibleRuntime", err)
	}
}

func TestSelectIgnoresObservedButUngrantedProbe(t *testing.T) {
	c := pool()
	c[0].Observed = []string{"has:gpu"} // a daemon reporting a tag grants nothing
	if _, err := Select(c, req("has:gpu")); !errors.Is(err, ErrNoEligibleRuntime) {
		t.Fatalf("err = %v, want ErrNoEligibleRuntime", err)
	}
}

func TestSelectFailsOverWhenHomeOffline(t *testing.T) {
	c := pool()
	c[0].Online = false
	d := mustSelect(t, c, req())
	if d.RuntimeID != build || d.Reason != ReasonHomeOffline {
		t.Fatalf("got %v %q, want build host with %q", d.RuntimeID, d.Reason, ReasonHomeOffline)
	}
}

func TestSelectTreatsStaleHeartbeatAsOffline(t *testing.T) {
	c := pool()
	c[0].LastSeen = now.Add(-151 * time.Second)
	d := mustSelect(t, c, req())
	if d.RuntimeID != build || d.Reason != ReasonHomeOffline {
		t.Fatalf("got %v %q, want build host with %q", d.RuntimeID, d.Reason, ReasonHomeOffline)
	}
}

func TestSelectFailsOverWhenHomeFull(t *testing.T) {
	c := pool()
	c[0].Active = 2
	d := mustSelect(t, c, req())
	if d.RuntimeID != build || d.Reason != ReasonHomeFull {
		t.Fatalf("got %v %q, want build host with %q", d.RuntimeID, d.Reason, ReasonHomeFull)
	}
}

func TestSelectHoldsWhenNoPeerQualifies(t *testing.T) {
	c := pool()
	c[0].Online = false
	c[1].Online = false
	if _, err := Select(c, req()); !errors.Is(err, ErrNoEligibleRuntime) {
		t.Fatalf("err = %v, want ErrNoEligibleRuntime (hold, never an exclusive host)", err)
	}
}

func TestSelectNeverRoutesBuildToDeployOnlyHost(t *testing.T) {
	c := pool()
	c[1].Online = false
	c[3].Online = false
	// Even if an operator also grants role:build to the deploy-only host, its
	// exclusivity keeps build work off it.
	c[2].Granted = append(c[2].Granted, "role:build")
	if d, err := Select(c, req("role:build")); !errors.Is(err, ErrNoEligibleRuntime) {
		t.Fatalf("build task routed to %v (err %v), want hold", d.RuntimeID, err)
	}
	d := mustSelect(t, c, req("role:deploy"))
	if d.RuntimeID != deploy {
		t.Fatalf("deploy task went to %v, want the deploy-only host", d.RuntimeID)
	}
}

func TestSelectSendsOnlyMacOSBuildsToMacOSHost(t *testing.T) {
	c := pool()
	c[1].Online = false
	if _, err := Select(c, req("role:build")); !errors.Is(err, ErrNoEligibleRuntime) {
		t.Fatalf("generic build err = %v, want hold rather than the macOS-exclusive host", err)
	}
	d := mustSelect(t, c, req("role:build", "has:macos"))
	if d.RuntimeID != macos {
		t.Fatalf("macOS build went to %v, want the macOS host", d.RuntimeID)
	}
}

func TestSelectPrefersFastRoleOnlyWithoutExplicitRequirements(t *testing.T) {
	c := pool()
	r := req()
	r.Home = build // home is the build host, but plain work prefers role:fast
	d := mustSelect(t, c, r)
	if d.RuntimeID != fast || d.Reason != ReasonPreferredRole {
		t.Fatalf("got %v %q, want fast host with %q", d.RuntimeID, d.Reason, ReasonPreferredRole)
	}
}

func TestSelectRanksByFreeSlotsThenRuntimeID(t *testing.T) {
	c := []Candidate{
		{RuntimeID: id(9), Provider: "claude", Online: true, LastSeen: now, MaxConcurrent: 4, Active: 3, Granted: []string{"role:build"}},
		{RuntimeID: id(8), Provider: "claude", Online: true, LastSeen: now, MaxConcurrent: 4, Active: 1, Granted: []string{"role:build"}},
		{RuntimeID: id(7), Provider: "claude", Online: true, LastSeen: now, MaxConcurrent: 2, Active: 1, Granted: []string{"role:build"}},
		{RuntimeID: id(6), Provider: "claude", Online: true, LastSeen: now, MaxConcurrent: 4, Active: 1, Granted: []string{"role:build"}},
	}
	if d := mustSelect(t, c, Request{Home: id(1), Provider: "claude", Require: []string{"role:build"}, Now: now, StaleAfter: time.Minute}); d.RuntimeID != id(6) {
		t.Fatalf("got %v, want the lowest ID among the freest runtimes", d.RuntimeID)
	}
}

func TestSelectRequiresSameProvider(t *testing.T) {
	c := pool()
	c[0].Online = false
	c[1].Provider = "codex"
	if _, err := Select(c, req()); !errors.Is(err, ErrNoEligibleRuntime) {
		t.Fatalf("err = %v, want no cross-provider failover", err)
	}
}

func TestSelectRejectsUnknownTags(t *testing.T) {
	for _, tag := range []string{"build-host", "role:", "Role:build", "gpu:yes", "has:docker extra"} {
		if _, err := Select(pool(), req(tag)); !errors.Is(err, ErrInvalidTag) {
			t.Errorf("tag %q: err = %v, want ErrInvalidTag", tag, err)
		}
	}
}

func TestSelectRejectsConflictingWorkloadRoles(t *testing.T) {
	c := pool()
	c[1].Online = false
	c[2].Granted = append(c[2].Granted, "role:build") // deploy-only host, exclusive to role:deploy
	if d, err := Select(c, req("role:build", "role:deploy")); !errors.Is(err, ErrConflictingTags) {
		t.Fatalf("build+deploy request got %v (err %v), want ErrConflictingTags", d.RuntimeID, err)
	}
	if d := mustSelect(t, pool(), req("role:build", "role:build")); d.RuntimeID != build {
		t.Fatalf("a repeated role is not a conflict: got %v", d.RuntimeID)
	}
}
