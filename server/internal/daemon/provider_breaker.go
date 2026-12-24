package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// Provider circuit breaker (RC-328). After repeated provider failures the daemon
// stops claiming for that provider scope, so work stays queued instead of
// failing. While held, Codex scopes are probed with a tiny turn of the daemon's
// own; other providers let one queued task at a time probe. A success lifts the
// hold in steps.
const (
	breakerThreshold = 3
	// Five minutes, not two: a first-turn timeout takes a full minute, so three
	// serial failures span just over two minutes.
	breakerWindow    = 5 * time.Minute
	breakerFirstWait = time.Minute
	// Recovery is noticed at most this late. Going to 30 minutes would save few
	// probes (23 against 17 over the replayed outage) and double that.
	breakerMaxWait   = 15 * time.Minute
	breakerDrainDone = 8 // in-flight allowance at which draining ends
)

type breakerScope struct {
	failures  []time.Time
	reason    string // why it is open; empty means closed
	wait      time.Duration
	nextProbe time.Time
	probe     string // task id of the probe in flight
	limit     int    // in-flight allowance while draining; 0 means unlimited
	inflight  map[string]bool

	turnProbe agent.CodexTurnProbe // nil: a queued task probes instead
	probing   bool
}

// providerBreaker is in memory on purpose: a restarted daemon starts closed and
// reopens after breakerThreshold failures. The zero value is ready to use.
type providerBreaker struct {
	mu     sync.Mutex
	scopes map[string]*breakerScope
}

func (b *providerBreaker) scope(key string) *breakerScope {
	if b.scopes == nil {
		b.scopes = make(map[string]*breakerScope)
	}
	if b.scopes[key] == nil {
		b.scopes[key] = &breakerScope{inflight: make(map[string]bool)}
	}
	return b.scopes[key]
}

// allowance reports whether claims for key are restricted, and to how many.
func (b *providerBreaker) allowance(key string, now time.Time) (n int, restricted bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scope(key)
	switch {
	case s.reason != "":
		if s.turnProbe == nil && s.probe == "" && !now.Before(s.nextProbe) {
			return 1, true
		}
		return 0, true
	case s.limit > 0:
		return max(s.limit-len(s.inflight), 0), true
	}
	return 0, false
}

// admit records a claimed task. The first one claimed while open is the probe.
func (b *providerBreaker) admit(key, taskID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scope(key)
	s.inflight[taskID] = true
	if s.reason != "" && s.probe == "" && s.turnProbe == nil {
		s.probe = taskID
	}
}

// release frees a task's place. A probe that ended without a provider verdict
// (cancelled, or failed on its own) lets the next queued task probe.
func (b *providerBreaker) release(key, taskID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scope(key)
	delete(s.inflight, taskID)
	if s.probe == taskID {
		s.probe = ""
	}
}

func (b *providerBreaker) setTurnProbe(key string, probe agent.CodexTurnProbe) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.scope(key).turnProbe = probe
}

// startProbe hands out the scope's probe when one is due and none is running.
func (b *providerBreaker) startProbe(key string, now time.Time) (agent.CodexTurnProbe, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scope(key)
	if s.reason == "" || s.turnProbe == nil || s.probing || now.Before(s.nextProbe) {
		return nil, false
	}
	s.probing = true
	return s.turnProbe, true
}

// finishProbe applies a probe result. A success admits one real task first.
func (b *providerBreaker) finishProbe(key string, err error, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scope(key)
	s.probing = false
	switch {
	case s.reason == "":
	case err == nil:
		s.reason, s.wait, s.limit = "", 0, 1
	case errors.Is(err, agent.ErrProbeUnavailable):
		s.turnProbe = nil
	default:
		s.wait = min(s.wait*2, breakerMaxWait)
		s.nextProbe = now.Add(s.wait)
	}
}

// skipProbe gives back a probe that was not run.
func (b *providerBreaker) skipProbe(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.scope(key).probing = false
}

// succeeded reports whether this success lifted a hold.
func (b *providerBreaker) succeeded(key string) (lifted bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scope(key)
	lifted = s.reason != ""
	s.failures = nil
	switch {
	case lifted:
		s.reason, s.probe, s.wait, s.limit = "", "", 0, 1
	case s.limit > 0:
		if s.limit *= 2; s.limit >= breakerDrainDone {
			s.limit = 0
		}
	}
	return lifted
}

// failed records a provider failure and reports whether it opened the breaker.
// reset is the provider's own reset time, zero when it gave none.
func (b *providerBreaker) failed(key, taskID, reason string, now, reset time.Time) (opened bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scope(key)
	switch {
	case s.reason != "":
		// Only the probe moves an open breaker; runs that started before it
		// opened say nothing new.
		if s.probe != taskID {
			return false
		}
		s.probe, s.wait = "", min(s.wait*2, breakerMaxWait)
	case s.limit > 0:
		opened, s.wait = true, breakerFirstWait
	default:
		s.failures = slices.DeleteFunc(append(s.failures, now), func(t time.Time) bool {
			return now.Sub(t) > breakerWindow
		})
		if len(s.failures) < breakerThreshold {
			return false
		}
		opened, s.wait = true, breakerFirstWait
	}
	s.reason, s.limit, s.failures = reason, 0, nil
	s.nextProbe = now.Add(s.wait)
	if reset.After(now) {
		s.nextProbe = reset
	}
	return opened
}

// held describes each open scope, for `daemon status`.
func (b *providerBreaker) held() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for key, s := range b.scopes {
		if s.reason == "" {
			continue
		}
		next := "next probe at " + s.nextProbe.Format(time.RFC3339)
		if s.probing {
			next = "probe running"
		} else if s.probe != "" {
			next = "probe running: task " + s.probe
		}
		out = append(out, fmt.Sprintf("%s: provider failing (%s); queued tasks wait, %s", strings.TrimSuffix(key, "/"), s.reason, next))
	}
	sort.Strings(out)
	return out
}

// breakerKey scopes a runtime by provider and runtime profile: the daemon's
// built-in runtimes of one provider share one CLI login.
// ponytail: an agent with its own credential in custom env shares the scope,
// because the daemon learns the agent only after claiming.
func (d *Daemon) breakerKey(runtimeID string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	rt := d.runtimeIndex[runtimeID]
	return rt.Provider + "/" + rt.ProfileID
}

// observeProviderOutcome feeds one finished run into the breaker. Failures of
// the task itself are ignored.
func (d *Daemon) observeProviderOutcome(task Task, completed bool, reason, errMsg string) {
	key := d.breakerKey(task.RuntimeID)
	if completed {
		if d.breaker.succeeded(key) {
			d.logger.Info("provider answers again; draining the queue", "scope", key)
		}
		return
	}
	var reset time.Time
	switch taskfailure.Reason(reason) {
	case taskfailure.ReasonAgentProviderQuotaLimit, taskfailure.ReasonAgentProviderCapacityOrRateLimit:
		reset = d.exhaustedUntil(task.RuntimeID)
	case taskfailure.ReasonAgentProviderServerError, taskfailure.ReasonAgentProviderNetwork:
	default:
		// Codex accepted the turn and never answered: the provider path, not
		// the task. A stall later in a run does not count.
		if !strings.Contains(errMsg, agent.CodexFirstTurnNoProgressMarker) {
			return
		}
		reason = "no progress after turn start"
	}
	if d.breaker.failed(key, task.ID, reason, time.Now(), reset) {
		d.logger.Warn("provider failing; holding queued tasks", "scope", key, "reason", reason)
	}
}

// exhaustedUntil is the latest reset among the runtime's used-up quota windows.
func (d *Daemon) exhaustedUntil(runtimeID string) (reset time.Time) {
	d.rateLimitMu.Lock()
	defer d.rateLimitMu.Unlock()
	for _, w := range d.rateLimitLastPosted[runtimeID].Windows {
		used := w.Status == agent.RateLimitStatusRejected || (w.UsedPercent != nil && *w.UsedPercent >= 100)
		if used && w.ResetsAt != nil && w.ResetsAt.After(reset) {
			reset = *w.ResetsAt
		}
	}
	return reset
}

// captureTurnProbe remembers how to probe this runtime's provider the way the
// task about to start reaches it.
// ponytail: custom args that redirect the provider are not copied, and the last
// started task's credential and model stand for the scope.
func (d *Daemon) captureTurnProbe(runtimeID string, cmd agent.Command, env map[string]string, model, codexHome string) {
	probe, err := agent.NewCodexTurnProbe(cmd, env, model, codexHome)
	if err != nil {
		d.logger.Warn("provider probe unavailable; a queued task will probe", "error", err)
	}
	d.breaker.setTurnProbe(d.breakerKey(runtimeID), probe)
}

// maybeProbe runs a due probe in the background, only while a task is queued.
func (d *Daemon) maybeProbe(ctx context.Context, key string, runtimeIDs []string) {
	probe, ok := d.breaker.startProbe(key, time.Now())
	if !ok {
		return
	}
	go func() {
		queued, err := d.hasQueuedTask(ctx, runtimeIDs)
		if !queued {
			if err != nil {
				d.logger.Debug("list queued tasks for probe", "scope", key, "error", err)
			}
			d.breaker.skipProbe(key)
			return
		}
		tokens, err := probe(ctx)
		if ctx.Err() != nil {
			d.breaker.skipProbe(key)
			return
		}
		d.logger.Info("provider probe", "scope", key, "ok", err == nil, "tokens", tokens, "error", err)
		d.breaker.finishProbe(key, err, time.Now())
		signalPollerWakeup(d.pollerWakeup)
	}()
}

func (d *Daemon) hasQueuedTask(ctx context.Context, runtimeIDs []string) (bool, error) {
	for _, id := range runtimeIDs {
		var pending []struct {
			Status string `json:"status"`
		}
		if err := d.client.getJSON(ctx, "/api/daemon/runtimes/"+url.PathEscape(id)+"/tasks/pending", &pending); err != nil {
			return false, err
		}
		for _, task := range pending {
			if task.Status == "queued" {
				return true, nil
			}
		}
	}
	return false, nil
}

// claimUnheld is claimTasksWSFirst minus held scopes. Unrestricted runtimes are
// claimed together; each restricted scope gets its own claim capped at its
// allowance, so a probe is exactly one task.
func (d *Daemon) claimUnheld(ctx context.Context, runtimeIDs []string, maxTasks int, forceRecheck []string) (claimTasksResult, error) {
	var free []string
	restricted := map[string][]string{}
	allowed := map[string]int{}
	for _, id := range runtimeIDs {
		key := d.breakerKey(id)
		if n, limited := d.breaker.allowance(key, time.Now()); limited {
			restricted[key], allowed[key] = append(restricted[key], id), n
		} else {
			free = append(free, id)
		}
	}
	if len(restricted) == 0 {
		return d.claimTasksWSFirst(ctx, d.cfg.DaemonID, runtimeIDs, maxTasks, forceRecheck...)
	}
	var out claimTasksResult
	claim := func(ids []string, n int) error {
		forced := slices.DeleteFunc(slices.Clone(forceRecheck), func(id string) bool { return !slices.Contains(ids, id) })
		res, err := d.claimTasksWSFirst(ctx, d.cfg.DaemonID, ids, n, forced...)
		out.Tasks = append(out.Tasks, res.Tasks...)
		if res.ForceRecheckedRuntimeIDs != nil {
			if out.ForceRecheckedRuntimeIDs == nil {
				out.ForceRecheckedRuntimeIDs = &[]string{}
			}
			*out.ForceRecheckedRuntimeIDs = append(*out.ForceRecheckedRuntimeIDs, *res.ForceRecheckedRuntimeIDs...)
		}
		return err
	}
	// The result carries no scheduling hint, so the poller keeps its short
	// interval and probes on time.
	if len(free) > 0 {
		if err := claim(free, maxTasks); err != nil {
			return out, err
		}
	}
	for key, ids := range restricted {
		d.maybeProbe(ctx, key, ids)
		if n := min(allowed[key], maxTasks-len(out.Tasks)); n > 0 {
			if err := claim(ids, n); err != nil {
				// Tasks already claimed must still be dispatched.
				if len(out.Tasks) == 0 {
					return out, err
				}
				d.logger.Warn("claim for a restricted provider failed", "scope", key, "error", err)
			}
		}
	}
	return out, nil
}
