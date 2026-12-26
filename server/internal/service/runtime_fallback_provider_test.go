package service

import (
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

const (
	quotaOut    = "agent_error.provider_quota_limit"
	rateLimited = "agent_error.provider_capacity_or_rate_limit"
)

// run records a finished run on entry i at the fixture's clock. An empty
// reason is a completed run.
func (f *fallbackFixture) run(i int, reason string) {
	f.t.Helper()
	cols := testutil.Cols{"runtime_id": f.runtimes[i], "completed_at": f.now}
	status := "completed"
	cols["started_at"] = f.now
	if reason != "" {
		status, cols["failure_reason"] = "failed", reason
	}
	f.queue(status, cols)
}

func (f *fallbackFixture) claimOn(i int) string {
	f.t.Helper()
	task, err := f.svc.ClaimTaskForRuntime(f.t.Context(), util.MustParseUUID(f.runtimes[i]))
	if err != nil {
		f.t.Fatal(err)
	}
	if task == nil {
		return ""
	}
	return util.UUIDToString(task.ID)
}

func (f *fallbackFixture) notices() (n int) {
	f.t.Helper()
	if err := f.pool.QueryRow(f.t.Context(),
		`SELECT count(*) FROM inbox_item WHERE workspace_id = $1 AND details ? 'exhausted_provider'`, f.fx.WorkspaceID).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// Three rate-limited runs in a row take the provider out: the next sweep moves
// the agent past the other runtime of that provider, and the waiting run starts
// there once.
func TestRuntimeFallbackMovesOffAnExhaustedProvider(t *testing.T) {
	f := newFallbackFixture(t, true)
	queued := f.queue("queued", nil)

	f.run(0, rateLimited)
	f.sweep(30 * time.Second)
	f.wantAt(0, "one short 429")
	f.run(0, "")
	f.now = f.now.Add(time.Second)
	f.run(0, rateLimited)
	f.run(0, rateLimited)
	f.sweep(30 * time.Second)
	f.wantAt(0, "two 429 since the last completed run")

	f.run(0, rateLimited)
	f.sweep(30 * time.Second)
	f.wantAt(2, "three 429 in a row")
	if to, reason := f.logged(); to != 2 || reason != RuntimeMoveExhausted {
		t.Fatalf("recorded move to entry %d (%s), want 2 (%s)", to, reason, RuntimeMoveExhausted)
	}
	if got := f.claimOn(2); got != queued {
		t.Fatalf("entry 2 claimed %q, want the waiting run %s", got, queued)
	}
	if got := f.claimOn(2) + f.claimOn(0); got != "" {
		t.Fatalf("run %q was claimed a second time", got)
	}
}

// Nothing tells the server that a provider nobody runs on is back, so the
// agent tries it again an hour after the last failure and ten stable minutes.
func TestRuntimeFallbackReturnsWhenTheProviderAnswers(t *testing.T) {
	for name, answer := range map[string]func(*fallbackFixture){
		"a run completes there":      func(f *fallbackFixture) { f.run(1, "") },
		"the failure is an hour old": func(f *fallbackFixture) { f.now = f.now.Add(time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFallbackFixture(t, true)
			f.run(0, quotaOut)
			f.sweep(30 * time.Second)
			f.wantAt(2, "quota used up")
			f.sweep(30 * time.Minute)
			f.wantAt(2, "no answer yet")

			f.now = f.now.Add(time.Second)
			answer(f)
			f.sweep(30 * time.Second)
			f.sweep(9 * time.Minute)
			f.wantAt(2, "back for 9 minutes")
			f.sweep(time.Minute)
			f.wantAt(0, "back for 10 minutes")
		})
	}
}

// usedUp stores a full window of entry i's runtime that resets in three days.
func (f *fallbackFixture) usedUp(i int, window string, credits bool) {
	f.t.Helper()
	f.exec(`INSERT INTO runtime_rate_limit (runtime_id, workspace_id, snapshot, observed_at)
		VALUES ($1, $2, jsonb_build_object('credits', jsonb_build_object('has_credits', $5::bool),
			'windows', jsonb_build_array(jsonb_build_object('kind', $3::text, 'used_percent', 100, 'resets_at', $4::timestamptz))), now())`,
		f.runtimes[i], f.fx.WorkspaceID, window, f.now.Add(3*24*time.Hour), credits)
}

// A runtime that still reports a used-up window keeps its provider out until
// that window resets, however old the failure is: the daemon holds its claims
// until then, whichever the window and with or without credits.
func TestRuntimeFallbackWaitsForTheReportedReset(t *testing.T) {
	for name, tt := range map[string]struct {
		window  string
		credits bool
	}{
		"plan window":     {window: "weekly"},
		"one model's cap": {window: "weekly_opus"},
		"with credits":    {window: "weekly", credits: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFallbackFixture(t, true)
			f.run(0, rateLimited)
			f.usedUp(0, tt.window, tt.credits)
			f.sweep(2 * time.Hour)
			f.wantAt(2, name)
			f.sweep(2 * 24 * time.Hour)
			f.wantAt(2, "a day before the reset")
			f.sweep(24 * time.Hour)
			f.sweep(10 * time.Minute)
			f.wantAt(0, "after the reset")
		})
	}
}

// A completed run says nothing about a used-up runtime when it started before
// the failures, or ran on another account of the same provider.
func TestRuntimeFallbackCompletionKeepsAUsedUpRuntimeOut(t *testing.T) {
	for name, tt := range map[string]struct {
		entry int
		early bool
	}{
		"a run started before the failures": {entry: 0, early: true},
		"a run on another runtime":          {entry: 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFallbackFixture(t, true)
			started := f.now
			f.now = f.now.Add(time.Minute)
			for range 3 {
				f.run(0, quotaOut)
			}
			f.usedUp(0, "weekly", false)
			f.sweep(30 * time.Second)
			f.wantAt(2, "quota used up")

			f.now = f.now.Add(time.Second)
			if !tt.early {
				started = f.now
			}
			f.queue("completed", testutil.Cols{"runtime_id": f.runtimes[tt.entry], "started_at": started, "completed_at": f.now})
			f.sweep(30 * time.Second)
			f.sweep(time.Hour)
			f.wantAt(2, name)
		})
	}
}

// Without a used-up window a run that started before the failure still says
// nothing: the provider is not back.
func TestRuntimeFallbackEarlierRunIsNoRecovery(t *testing.T) {
	f := newFallbackFixture(t, true)
	started := f.now
	f.now = f.now.Add(time.Minute)
	f.run(0, quotaOut)
	f.now = f.now.Add(time.Second)
	f.queue("completed", testutil.Cols{"runtime_id": f.runtimes[0], "started_at": started, "completed_at": f.now})
	f.sweep(30 * time.Second)
	f.wantAt(2, "only an earlier run completed")
}

// A reviewer lists only runtimes of another lab than its authors'. When those
// are out, its run waits instead of going to a runtime it does not list.
func TestRuntimeFallbackWaitsWithoutAUsableEntry(t *testing.T) {
	f := newFallbackFixture(t, true)
	f.exec(`DELETE FROM agent_runtime_pool_member WHERE agent_id = $1 AND runtime_id <> $2`, f.agentID, f.runtimes[2])
	f.exec(`UPDATE agent SET runtime_id = $2 WHERE id = $1`, f.agentID, f.runtimes[2])
	queued := f.queue("queued", nil)
	f.run(2, quotaOut)
	f.sweep(30 * time.Second)
	f.wantAt(2, "no other entry")
	var status, runtimeID string
	if err := f.pool.QueryRow(t.Context(), `SELECT status, runtime_id::text FROM agent_task_queue WHERE id = $1`, queued).Scan(&status, &runtimeID); err != nil {
		t.Fatal(err)
	}
	if status != "queued" || runtimeID != f.runtimes[2] {
		t.Fatalf("waiting run is %s on %s, want queued on the listed runtime", status, runtimeID)
	}
	if n := f.notices(); n != 1 {
		t.Fatalf("notices = %d, want 1", n)
	}
}

func TestRuntimeFallbackNoticesOncePerOutage(t *testing.T) {
	f := newFallbackFixture(t, true)
	for range 3 {
		f.run(0, quotaOut)
		f.sweep(30 * time.Second)
		// Another agent, or the same one after a person reset it, hits it again.
		f.exec(`UPDATE agent SET runtime_id = $2 WHERE id = $1`, f.agentID, f.runtimes[0])
	}
	f.sweep(30 * time.Second)
	if n := f.notices(); n != 1 {
		t.Fatalf("notices during one outage = %d, want 1", n)
	}

	// The notice is stamped by the database clock.
	f.now = time.Now().Add(time.Minute)
	f.run(0, "")
	f.now = f.now.Add(time.Second)
	f.run(0, quotaOut)
	f.exec(`UPDATE agent SET runtime_id = $2 WHERE id = $1`, f.agentID, f.runtimes[0])
	f.sweep(30 * time.Second)
	if n := f.notices(); n != 2 {
		t.Fatalf("notices after a second outage = %d, want 2", n)
	}
}

// With the switch off the move is only recorded and nobody is told.
func TestRuntimeFallbackExhaustedLogOnly(t *testing.T) {
	f := newFallbackFixture(t, false)
	f.run(0, quotaOut)
	f.sweep(30 * time.Second)
	f.wantAt(0, "log only")
	if to, reason := f.logged(); to != 2 || reason != RuntimeMoveExhausted {
		t.Fatalf("recorded move to entry %d (%s), want 2 (%s)", to, reason, RuntimeMoveExhausted)
	}
	if n := f.notices(); n != 0 {
		t.Fatalf("notices = %d, want 0", n)
	}
}
