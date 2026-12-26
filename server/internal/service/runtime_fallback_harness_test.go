package service

import (
	"math/rand"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/util"
)

// The harness plays one hour of an agent with three machines on a fake clock
// and compares three rules on the same outages, arrivals and poll times:
//
//	ordered  this server's fallback (real sweep code, real claims, Postgres)
//	none     this server without a list (real claims, Postgres)
//	race     a MODEL of machines that all pull from one queue; no product is run
//
// Timings are the production ones. Wake-ups are not modelled, so a machine
// claims only when it polls; real starts after a move are sooner.
const (
	simTick      = 5 * time.Second
	simHour      = time.Hour
	simSweep     = 30 * time.Second
	simPoll      = 30 * time.Second
	simHeartbeat = 15 * time.Second
	simStale     = RuntimeHeartbeatStaleSeconds * time.Second
	simLease     = 45 * time.Second
	simPrepare   = 10 * time.Second
	simRun       = 4 * time.Minute
	simArrival   = 2 * time.Minute
	simCap       = 5
)

type simWindow struct{ from, to time.Duration }

type simResult struct {
	restarts                          []time.Duration // machine loss to the next start elsewhere
	starts, stranded, lower, unstable int
	losses, unfinished                int
	unfinishedRuns                    []*simClaim
}

type simClaim struct {
	task               string
	machine            int
	claimed            time.Duration
	started, abandoned bool
}

// simBackend is where the rules differ.
type simBackend interface {
	arrive() string
	setOnline(machine int, online bool)
	sweep(now time.Duration)
	claim(machine int) string // "" when there is nothing to take
	start(task string)
	finish(task string)
	leaseExpired(task string)
}

// simulate plays the hour. down lists when each machine is off.
func simulate(t *testing.T, b simBackend, rng *rand.Rand, down [3][]simWindow) simResult {
	t.Helper()
	alive := func(m int, at time.Duration) bool {
		return !slices.ContainsFunc(down[m], func(w simWindow) bool { return at >= w.from && at < w.to })
	}
	phase := func(d time.Duration) time.Duration { return time.Duration(rng.Int63n(int64(d/simTick))) * simTick }
	sweepAt, arriveAt := phase(simSweep), phase(simArrival)
	var pollAt [3]time.Duration
	var lastSeen, usableSince [3]time.Duration
	online := [3]bool{true, true, true}
	for m := range pollAt {
		pollAt[m] = phase(simPoll)
	}
	var res simResult
	var lossAt time.Duration = -1
	live := []*simClaim{}
	started := map[string]bool{}
	arrived := 0
	for now := time.Duration(0); now < simHour; now += simTick {
		for m := range online {
			up := alive(m, now)
			if m == 0 && !up && alive(0, now-simTick) {
				lossAt = now
				res.losses++
			}
			if !up {
				usableSince[m] = now + simTick
				continue
			}
			if now%simHeartbeat == 0 {
				lastSeen[m] = now
				if !online[m] {
					online[m] = true
					b.setOnline(m, true)
				}
			}
		}
		// The last ten minutes bring no new work, so what is left is stranded.
		if now%simArrival == arriveAt && now < simHour-10*time.Minute {
			b.arrive()
			arrived++
		}
		for _, r := range slices.Clone(live) {
			switch up := alive(r.machine, now); {
			case !r.started && up && now-r.claimed >= simPrepare:
				r.started = true
				b.start(r.task)
				if !started[r.task] {
					started[r.task] = true
					res.starts++
				}
				if lossAt >= 0 && r.machine != 0 && now >= lossAt {
					res.restarts, lossAt = append(res.restarts, now-lossAt), -1
				}
			case !r.started && !up && !r.abandoned && now-r.claimed >= simLease:
				r.abandoned = true
				b.leaseExpired(r.task)
			case r.started && up && now-r.claimed >= simPrepare+simRun:
				b.finish(r.task)
				live = slices.DeleteFunc(live, func(x *simClaim) bool { return x == r })
			}
		}
		if now%simSweep == sweepAt {
			for m := range online {
				if online[m] && now-lastSeen[m] > simStale {
					online[m] = false
					b.setOnline(m, false)
				}
			}
			b.sweep(now)
		}
		for _, m := range rng.Perm(3) { // no machine is favoured within a tick
			if !alive(m, now) || now%simPoll != pollAt[m] {
				continue
			}
			for task := b.claim(m); task != ""; task = b.claim(m) {
				live = slices.DeleteFunc(live, func(x *simClaim) bool { return x.task == task })
				live = append(live, &simClaim{task: task, machine: m, claimed: now})
				better, stable := false, false
				for h := range m {
					if alive(h, now) {
						better = true
						// two sweeps: one to see the entry usable, one to act
						stable = stable || now-usableSince[h] >= runtimeFallbackStable+2*simSweep
					}
				}
				if better {
					res.lower++
				}
				if stable {
					res.unstable++
				}
			}
		}
	}
	res.stranded = arrived - len(started)
	for _, r := range live {
		if r.started {
			res.unfinished++
			res.unfinishedRuns = append(res.unfinishedRuns, r)
		}
	}
	return res
}

// simServer runs the real claim path, and the real fallback when ordered.
type simServer struct {
	f       *fallbackFixture
	ordered bool
	base    time.Time
}

func (s *simServer) arrive() string { return s.f.queue("queued", nil) }
func (s *simServer) setOnline(m int, online bool) {
	s.f.setOnline(m, online)
}
func (s *simServer) sweep(now time.Duration) {
	if s.ordered {
		s.f.now = s.base.Add(now)
		s.f.sweep(0)
	}
}
func (s *simServer) claim(m int) string {
	task, err := s.f.svc.ClaimTaskForRuntime(s.f.t.Context(), util.MustParseUUID(s.f.runtimes[m]))
	if err != nil {
		s.f.t.Fatal(err)
	}
	if task == nil {
		return ""
	}
	return util.UUIDToString(task.ID)
}
func (s *simServer) start(id string) {
	s.f.exec(`UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1`, id)
}
func (s *simServer) finish(id string) {
	s.f.exec(`UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, id)
}
func (s *simServer) leaseExpired(id string) {
	s.f.exec(`UPDATE agent_task_queue SET prepare_lease_expires_at = now() - interval '1 second' WHERE id = $1`, id)
}

// simRace is one shared queue: whoever polls first takes the task, up to the
// same cap for the agent. An undelivered task returns when its lease ends.
type simRace struct {
	next, busy int
	queue      []string
}

func (s *simRace) arrive() string {
	s.next++
	s.queue = append(s.queue, strconv.Itoa(s.next))
	return s.queue[len(s.queue)-1]
}
func (s *simRace) setOnline(int, bool)   {}
func (s *simRace) sweep(time.Duration)   {}
func (s *simRace) start(string)          {}
func (s *simRace) finish(string)         { s.busy-- }
func (s *simRace) leaseExpired(t string) { s.busy--; s.queue = append(s.queue, t) }
func (s *simRace) claim(int) string {
	if len(s.queue) == 0 || s.busy == simCap {
		return ""
	}
	task := s.queue[0]
	s.queue, s.busy = s.queue[1:], s.busy+1
	return task
}

// TestRuntimeFallbackHarness prints the comparison and holds the ordered rule
// to its promises. RUNTIME_FALLBACK_TRIALS raises the number of hours played.
func TestRuntimeFallbackHarness(t *testing.T) {
	requireIsolatedFallbackDB(t)
	trials := 2
	if n, err := strconv.Atoi(os.Getenv("RUNTIME_FALLBACK_TRIALS")); err == nil && n > 0 {
		trials = n
	}
	scenarios := []struct {
		name string
		down func(at time.Duration) [3][]simWindow
	}{
		{"first machine lost for good", func(at time.Duration) [3][]simWindow {
			return [3][]simWindow{{{at, simHour}}}
		}},
		{"first two machines lost for good", func(at time.Duration) [3][]simWindow {
			return [3][]simWindow{{{at, simHour}}, {{at, simHour}}}
		}},
		{"first machine flaps 5 min off, 5 min on", func(at time.Duration) [3][]simWindow {
			return [3][]simWindow{{{at, at + 5*time.Minute}, {at + 10*time.Minute, at + 15*time.Minute}, {at + 20*time.Minute, at + 25*time.Minute}}}
		}},
	}
	for _, sc := range scenarios {
		for _, rule := range []string{"ordered", "none", "race"} {
			var all simResult
			var recovery startedRecoveryResult
			for trial := range trials {
				seed := int64(trial + 1)
				at := 10*time.Minute + time.Duration(rand.New(rand.NewSource(seed)).Int63n(60))*simTick
				var b simBackend = &simRace{}
				if rule != "race" {
					f := newFallbackFixture(t, true)
					b = &simServer{f: f, ordered: rule == "ordered", base: f.now}
				}
				r := simulate(t, b, rand.New(rand.NewSource(seed)), sc.down(at))
				if rule == "ordered" {
					recovered := b.(*simServer).recoverStarted(r.unfinishedRuns, false)
					recovery.add(recovered)
				}
				all.restarts = append(all.restarts, r.restarts...)
				all.starts += r.starts
				all.stranded += r.stranded
				all.lower += r.lower
				all.unstable += r.unstable
				all.losses += r.losses
				all.unfinished += r.unfinished
			}
			median, worst := "never", "never"
			if n := len(all.restarts); n > 0 {
				slices.Sort(all.restarts)
				median, worst = all.restarts[n/2].String(), all.restarts[n-1].String()
			}
			t.Logf("%-40s %-8s hours=%d started=%d stranded=%d restart(median/worst)=%s/%s below_a_live_better_entry=%d below_a_stable_better_entry=%d losses=%d restarts=%d unfinished_started=%d",
				sc.name, rule, trials, all.starts, all.stranded, median, worst, all.lower, all.unstable, all.losses, len(all.restarts), all.unfinished)
			if rule != "ordered" {
				continue
			}
			recovery.report(t, sc.name)
			if recovery.completed != all.unfinished || recovery.failed+recovery.stuck+recovery.twice != 0 {
				t.Errorf("started runs not recovered exactly once: unfinished=%d outcome=%+v", all.unfinished, recovery)
			}
			// Detection, one sweep, one poll, the prepare time, and a tick of
			// rounding for each.
			limit := simStale + simSweep + simPoll + simPrepare + 4*simTick
			if all.stranded != 0 || all.unstable != 0 || len(all.restarts) != all.losses || len(all.restarts) == 0 || all.restarts[len(all.restarts)-1] > limit {
				t.Errorf("%s: stranded=%d, below a stable better entry=%d, restarts=%v (limit %s)", sc.name, all.stranded, all.unstable, all.restarts, limit)
			}
		}
	}
}
