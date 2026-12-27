package daemon

import (
	"context"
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
// hold in steps. A task succeeds with its first answer, not when it ends: a run
// can take an hour.
//
// A broken turn probe must not be worse than no breaker: after a few failures in
// a row one real task is the test, and if it is answered the probe is dropped.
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
	// Failed turn probes in a row before a real task is tried.
	breakerProbeFails = 3
	// Longer than the probe's own limit: this one covers a probe that hangs.
	breakerProbeTimeout = 2 * time.Minute
)

type breakerScope struct {
	failures  []time.Time
	reason    string    // why it is open; empty means closed
	heldSince time.Time // first opening, retained across failed probes
	wait      time.Duration
	nextProbe time.Time
	probe     string // task id of the probe in flight
	limit     int    // in-flight allowance while draining; 0 means unlimited
	running   int    // claimed tasks the provider has not answered yet

	turnProbe  agent.CodexTurnProbe // nil: a queued task probes instead
	probing    bool
	probeFails int
	testByTask bool // the turn probe keeps failing: try one real task
	probeBad   bool // a real task passed while it failed: unused until restart
}

// taskProbes reports whether a queued task is what tests an open scope.
func (s *breakerScope) taskProbes() bool { return s.turnProbe == nil || s.testByTask }

// providerBreaker is in memory on purpose: a restarted daemon starts closed and
// reopens after breakerThreshold failures. The zero value is ready to use.
type providerBreaker struct {
	mu           sync.Mutex
	scopes       map[string]*breakerScope
	tasks        map[string]*breakerTask // claimed tasks by id
	probeTimeout time.Duration           // zero means breakerProbeTimeout; tests shorten it
}

type breakerTask struct {
	key      string
	answered bool
}

func (b *providerBreaker) scope(key string) *breakerScope {
	if b.scopes == nil {
		b.scopes = make(map[string]*breakerScope)
	}
	if b.scopes[key] == nil {
		b.scopes[key] = &breakerScope{}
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
		if s.taskProbes() && s.probe == "" && !now.Before(s.nextProbe) {
			return 1, true
		}
		return 0, true
	case s.limit > 0:
		return max(s.limit-s.running, 0), true
	}
	return 0, false
}

// admit records a claimed task. The first one claimed while open is the probe.
func (b *providerBreaker) admit(key, taskID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scope(key)
	s.running++
	if b.tasks == nil {
		b.tasks = make(map[string]*breakerTask)
	}
	b.tasks[taskID] = &breakerTask{key: key}
	if s.reason != "" && s.probe == "" && s.taskProbes() {
		s.probe = taskID
	}
}

// release frees a task's place. A probe that ended without a provider verdict
// (cancelled, or failed on its own) lets the next queued task probe.
func (b *providerBreaker) release(key, taskID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scope(key)
	if t := b.tasks[taskID]; t == nil || !t.answered {
		s.running--
	}
	delete(b.tasks, taskID)
	if s.probe == taskID {
		s.probe = ""
	}
}

func (b *providerBreaker) setTurnProbe(key string, probe agent.CodexTurnProbe) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if s := b.scope(key); !s.probeBad {
		s.turnProbe = probe
	}
}

// startProbe hands out the scope's probe when one is due and none is running.
func (b *providerBreaker) startProbe(key string, now time.Time) (agent.CodexTurnProbe, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scope(key)
	if s.reason == "" || s.taskProbes() || s.probing || now.Before(s.nextProbe) {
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
		s.reason, s.wait, s.limit, s.probeFails = "", 0, 1, 0
	default:
		s.wait = min(s.wait*2, breakerMaxWait)
		s.nextProbe = now.Add(s.wait)
		if s.probeFails++; s.probeFails >= breakerProbeFails {
			s.testByTask, s.nextProbe = true, now
		}
	}
}

// skipProbe gives back a probe that was not run.
func (b *providerBreaker) skipProbe(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.scope(key).probing = false
}

// answered records a claimed task's first answer from the provider. It frees
// the task's drain place and counts as its success; later calls do nothing.
func (b *providerBreaker) answered(taskID string) (key string, lifted, probeDropped bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.tasks[taskID]
	if t == nil || t.answered {
		return "", false, false
	}
	t.answered = true
	s := b.scope(t.key)
	s.running--
	// A closed breaker forgets failures only when a task completes: a provider
	// that answers and then fails every run must still open it.
	if s.reason != "" || s.limit > 0 {
		lifted, probeDropped = s.success(taskID)
	}
	return t.key, lifted, probeDropped
}

// succeeded records a completed task. One already counted by its first answer
// only clears the failures.
func (b *providerBreaker) succeeded(key, taskID string) (lifted, probeDropped bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scope(key)
	if t := b.tasks[taskID]; t != nil && t.answered {
		if s.reason == "" {
			s.failures = nil
		}
		return false, false
	}
	return s.success(taskID)
}

// success reports whether it lifted a hold, and whether it showed the turn probe
// to be wrong. Only the probe task lifts a hold: a run that started before the
// hold opened says nothing about the provider now. The caller holds the lock.
func (s *breakerScope) success(taskID string) (lifted, probeDropped bool) {
	lifted = s.reason != ""
	if lifted && s.probe != taskID {
		return false, false
	}
	s.failures = nil
	if lifted && s.testByTask {
		probeDropped = true
		s.turnProbe, s.probeBad = nil, true
	}
	s.probeFails, s.testByTask = 0, false
	switch {
	case lifted:
		s.reason, s.probe, s.wait, s.limit = "", "", 0, 1
	case s.limit > 0:
		if s.limit *= 2; s.limit >= breakerDrainDone {
			s.limit = 0
		}
	}
	return lifted, probeDropped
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
		s.probeFails, s.testByTask = 0, false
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
	if opened {
		s.heldSince = now
	}
	s.reason, s.limit, s.failures = reason, 0, nil
	s.nextProbe = now.Add(s.wait)
	if reset.After(now) {
		s.nextProbe = reset
	}
	return opened
}

// providerHoldSince reports a runtime's shared provider/profile scope. A nil
// timestamp also clears a previously reported hold after recovery or restart.
func (d *Daemon) providerHoldSince(runtimeID string) *time.Time {
	key := d.breakerKey(runtimeID)
	d.breaker.mu.Lock()
	defer d.breaker.mu.Unlock()
	s := d.breaker.scopes[key]
	if s == nil || s.reason == "" {
		return nil
	}
	since := s.heldSince
	return &since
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
		switch {
		case s.probing || s.probe != "":
			next = "probe running"
		case s.testByTask:
			next = "next queued task is the test"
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
		lifted, probeDropped := d.breaker.succeeded(key, task.ID)
		d.logProviderRecovery(key, lifted, probeDropped)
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

// observeProviderAnswer feeds a running task's first answer into the breaker.
func (d *Daemon) observeProviderAnswer(taskID string) {
	key, lifted, probeDropped := d.breaker.answered(taskID)
	if key == "" {
		return
	}
	d.logProviderRecovery(key, lifted, probeDropped)
	// A drain place is free: claim now rather than at the next poll.
	signalPollerWakeup(d.pollerWakeup)
}

func (d *Daemon) logProviderRecovery(key string, lifted, probeDropped bool) {
	if lifted {
		d.logger.Info("provider answers again; draining the queue", "scope", key)
	}
	if probeDropped {
		d.logger.Warn("a task was answered while the provider probe kept failing; probe unused until restart", "scope", key)
	}
}

// isProviderAnswer reports whether msg is something only a working provider
// sends.
func isProviderAnswer(msg agent.Message) bool {
	switch msg.Type {
	case agent.MessageText, agent.MessageThinking:
		return !msg.Synthetic && msg.Content != ""
	case agent.MessageToolUse:
		return !msg.Synthetic
	}
	return false
}

// exhaustedUntil is the latest reset among the runtime's used-up quota windows.
// The server's runtime fallback reads the same windows (runtime_fallback.sql):
// change both together.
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
		if err != nil {
			// Not knowing must not hold the queue for good: probe anyway.
			d.logger.Debug("list queued tasks for probe", "scope", key, "error", err)
		} else if !queued {
			d.breaker.skipProbe(key)
			return
		}
		tokens, err := d.breaker.runProbe(ctx, probe)
		if ctx.Err() != nil {
			d.breaker.skipProbe(key)
			return
		}
		d.logger.Info("provider probe", "scope", key, "ok", err == nil, "tokens", tokens, "error", err)
		d.breaker.finishProbe(key, err, time.Now())
		signalPollerWakeup(d.pollerWakeup)
	}()
}

// runProbe returns after the time limit even if the probe itself does not.
func (b *providerBreaker) runProbe(ctx context.Context, probe agent.CodexTurnProbe) (int64, error) {
	limit := b.probeTimeout
	if limit == 0 {
		limit = breakerProbeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	type result struct {
		tokens int64
		err    error
	}
	done := make(chan result, 1)
	go func() {
		tokens, err := probe(ctx)
		done <- result{tokens, err}
	}()
	select {
	case r := <-done:
		return r.tokens, r.err
	case <-ctx.Done():
		return 0, fmt.Errorf("probe did not return: %w", ctx.Err())
	}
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
