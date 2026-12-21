package service

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/runpreset"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func (f *runPresetFixture) cohort() runpreset.Cohort {
	return runpreset.Cohort{Workspace: uuidString(f.workspace), Agent: uuidString(f.agent.ID), Runtime: uuidString(f.runtime),
		Work: runpreset.Routine, Policy: "p1", Revision: "eco-v1"}
}

// ecoTask reserves routine work on issue (a new one when invalid) and claims
// it with a capable daemon. The tier is whatever the evidence allows.
func (f *runPresetFixture) ecoTask(t *testing.T, canary bool, issue pgtype.UUID) (pgtype.UUID, db.AgentTaskRunPreset) {
	t.Helper()
	task := f.task(t)
	if issue.Valid {
		f.exec(t, `UPDATE agent_task_queue SET issue_id = $2 WHERE id = $1`, task, issue)
	}
	r := f.request(task, "triage")
	r.Canary = canary
	row, err := ReserveRunPreset(t.Context(), f.q, r, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := FreezeRunPreset(t.Context(), f.q, f.claim(t, task, f.now), true, f.now, f.launchArgs); err != nil {
		t.Fatalf("claim %s: %v", row.Tier, err)
	}
	return task, row
}

func (f *runPresetFixture) record(t *testing.T, task pgtype.UUID, outcome string) runpreset.Evidence {
	t.Helper()
	e, err := RecordRunPresetOutcome(t.Context(), f.q, task, f.owner, outcome)
	if err != nil {
		t.Fatalf("record %s: %v", outcome, err)
	}
	return e
}

// seed records n first decisions of other issues in the cohort, firstPass of
// them accepted first time, as the owner.
func (f *runPresetFixture) seed(t *testing.T, n, firstPass int, kinds ...string) {
	t.Helper()
	for i := range n {
		if kinds == nil {
			kinds = []string{"decision"}
		}
		f.exec(t, `INSERT INTO agent_task_run_preset_outcome (cohort, issue_id, kind, first_pass, task_id, workspace_id, recorded_by)
			SELECT $1, $2, k, k = 'decision' AND $3, gen_random_uuid(), $4, $5 FROM unnest($6::text[]) k`,
			f.cohort().Key(), pgtype.UUID{Bytes: [16]byte{byte(i), 0xec, 0x0}, Valid: true}, i < firstPass, f.workspace, f.owner, kinds)
	}
}

type ecoStop struct {
	reason                       string
	decisions, firstPass, reopen int
	reset                        bool
}

// stops reads each stop with the outcomes recorded up to it.

func (f *runPresetFixture) stops(t *testing.T) []ecoStop {
	t.Helper()
	rows, err := f.db.Query(t.Context(), `SELECT reason,
		(SELECT count(*) FILTER (WHERE kind = 'decision') FROM agent_task_run_preset_outcome o WHERE o.cohort = s.cohort AND o.recorded_at <= s.stopped_at),
		(SELECT count(*) FILTER (WHERE first_pass) FROM agent_task_run_preset_outcome o WHERE o.cohort = s.cohort AND o.recorded_at <= s.stopped_at),
		(SELECT count(*) FILTER (WHERE kind = 'quality_reopen') FROM agent_task_run_preset_outcome o WHERE o.cohort = s.cohort AND o.recorded_at <= s.stopped_at),
		reset_at IS NOT NULL
		FROM run_preset_eco_stop s WHERE cohort = $1 ORDER BY stopped_at, reset_at NULLS LAST`, f.cohort().Key())
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (s ecoStop, err error) {
		return s, r.Scan(&s.reason, &s.decisions, &s.firstPass, &s.reopen, &s.reset)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func wantEcoRefused(t *testing.T, err error, detail string) {
	t.Helper()
	var authz *ClaimDeliveryAuthzError
	if !errors.As(err, &authz) || authz.Reason != "error_run_preset_lapsed" || authz.Detail != detail {
		t.Fatalf("err = %v, want lapsed %s", err, detail)
	}
}

func TestRunPresetEcoStopsFromTheFirstDecisionAndHoldsPendingEco(t *testing.T) {
	f := rolledBack(t)
	canary, row := f.ecoTask(t, true, pgtype.UUID{})
	if row.Tier != "eco" || !row.CanaryCohort.Valid {
		t.Fatalf("canary = %+v", row)
	}
	if e := f.record(t, canary, RunPresetFirstPass); e.FirstDecisions != 1 || e.FirstPassAccepts != 1 || e.Accepted != 1 || e.Stopped {
		t.Fatalf("after first pass: %+v", e)
	}
	second, row := f.ecoTask(t, false, pgtype.UUID{})
	if row.Tier != "eco" || row.Reason != "routine_eco" {
		t.Fatalf("measured routine work = %+v", row)
	}
	pending, err := ReserveRunPreset(t.Context(), f.q, f.request(f.task(t), "triage"), f.now)
	if err != nil || pending.Tier != "eco" {
		t.Fatalf("pending eco: %+v, %v", pending, err)
	}
	if e := f.record(t, second, RunPresetChanges); e.Stopped { // 1 of 2 first-pass
		t.Fatalf("50%% first pass stopped: %+v", e)
	}
	third, _ := f.ecoTask(t, false, pgtype.UUID{})
	if e := f.record(t, third, RunPresetChanges); !e.Stopped { // 1 of 3
		t.Fatalf("33%% first pass did not stop: %+v", e)
	}
	if got := f.stops(t); len(got) != 1 || got[0] != (ecoStop{"first_pass_below_floor", 3, 1, 0, false}) {
		t.Fatalf("stops = %+v", got)
	}
	// The pending Eco is refused at claim, never delivered or rebound.
	_, err = FreezeRunPreset(t.Context(), f.q, f.claim(t, pending.TaskID, f.now), true, f.now, f.launchArgs)
	wantEcoRefused(t, err, "eco_quality_stopped")
	if n := f.attempts(t, pending.TaskID); n != 0 {
		t.Fatalf("refused claim wrote %d attempts", n)
	}
	if kept, err := f.q.GetAgentTaskRunPreset(t.Context(), pending.TaskID); err != nil || !reflect.DeepEqual(kept, pending) {
		t.Fatalf("reservation changed: %+v, %v", kept, err)
	}
	// New routine work takes Balanced; other classes are unaffected.
	for markers, want := range map[string][2]string{
		"triage":   {"balanced", "eco_quality_stopped"},
		"security": {"deep", "protected_deep_only"},
		"review":   {"balanced", "standard_balanced"},
	} {
		if got, err := ReserveRunPreset(t.Context(), f.q, f.request(f.task(t), markers), f.now); err != nil || got.Tier != want[0] || got.Reason != want[1] {
			t.Errorf("%s after stop: %+v, %v", markers, got, err)
		}
	}
	// Recovered counts keep the stop until an authorized reset.
	f.seed(t, 6, 6, "decision", "accepted")
	if e := f.record(t, second, RunPresetAccepted); !e.Stopped || runpreset.EcoBlock(f.cohort(), &e) != "quality_stopped" || e.Trip() != "" {
		t.Fatalf("recovered evidence: %+v", e)
	}
	if got := f.stops(t); len(got) != 1 {
		t.Fatalf("stops = %+v", got)
	}
}

func TestRunPresetEcoQualityEqualityStaysEligible(t *testing.T) {
	f := rolledBack(t)
	canary, _ := f.ecoTask(t, true, pgtype.UUID{})
	f.seed(t, 19, 8, "decision")
	f.seed(t, 9, 9, "accepted") // eight first-pass issues, one accepted after changes
	if e := f.record(t, canary, RunPresetFirstPass); e.Stopped || e.FirstDecisions != 20 || e.FirstPassAccepts != 9 || e.Accepted != 10 {
		t.Fatalf("45%% first pass: %+v", e)
	}
	if e := f.record(t, canary, RunPresetQualityReopen); e.Stopped || e.QualityReopens != 1 {
		t.Fatalf("10%% reopens: %+v", e)
	}
	if got, err := ReserveRunPreset(t.Context(), f.q, f.request(f.task(t), "triage"), f.now); err != nil || got.Tier != "eco" {
		t.Fatalf("at both limits: %+v, %v", got, err)
	}
	f.seed(t, 1, 0, "quality_reopen")
	if e := f.record(t, canary, RunPresetQualityReopen); !e.Stopped || e.QualityReopens != 2 {
		t.Fatalf("20%% reopens: %+v", e)
	}
	if got := f.stops(t); len(got) != 1 || got[0].reason != "reopen_above_ceiling" {
		t.Fatalf("stops = %+v", got)
	}
}

func TestRunPresetOutcomesCountEachLogicalTaskOnce(t *testing.T) {
	f := rolledBack(t)
	canary, row := f.ecoTask(t, true, pgtype.UUID{})
	for _, outcome := range []string{RunPresetAccepted, RunPresetQualityReopen, "merged"} {
		if _, err := RecordRunPresetOutcome(t.Context(), f.q, canary, f.owner, outcome); !errors.Is(err, ErrRunPresetOutcome) {
			t.Errorf("%s before a decision: %v", outcome, err)
		}
	}
	f.record(t, canary, RunPresetFirstPass)
	f.record(t, canary, RunPresetFirstPass)
	f.record(t, canary, RunPresetChanges) // a later decision is not a first decision
	// A rerun of the same issue is the same logical task.
	f.exec(t, `UPDATE agent_task_queue SET status = 'completed' WHERE id = $1`, canary)
	rerun, again := f.ecoTask(t, false, row.IssueID)
	if again.Tier != "eco" {
		t.Fatalf("rerun = %+v", again)
	}
	if e := f.record(t, rerun, RunPresetChanges); e != (runpreset.Evidence{Cohort: f.cohort(), FirstDecisions: 1, FirstPassAccepts: 1, Accepted: 1}) {
		t.Fatalf("duplicates counted: %+v", e)
	}
	unclaimed, err := ReserveRunPreset(t.Context(), f.q, f.request(f.task(t), "triage"), f.now)
	if err != nil {
		t.Fatal(err)
	}
	eco, _ := f.ecoTask(t, false, pgtype.UUID{})
	standard := f.task(t)
	if _, err := ReserveRunPreset(t.Context(), f.q, f.request(standard, "review"), f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := FreezeRunPreset(t.Context(), f.q, f.claim(t, standard, f.now), true, f.now, f.launchArgs); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		task, by pgtype.UUID
		want     error
	}{
		"unclaimed eco":     {unclaimed.TaskID, f.owner, ErrRunPresetOutcome},
		"balanced task":     {standard, f.owner, ErrRunPresetOutcome},
		"unreserved task":   {f.task(t), f.owner, ErrRunPresetOutcome},
		"plain member":      {eco, f.member, ErrRunPresetRecorder},
		"foreign owner":     {eco, newRunPresetFixture(t, f.db).owner, ErrRunPresetRecorder},
		"reopen unaccepted": {eco, f.owner, ErrRunPresetOutcome},
	} {
		if _, err := RecordRunPresetOutcome(t.Context(), f.q, tc.task, tc.by, RunPresetQualityReopen); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

func TestRunPresetEcoStopResetNeedsAnAdminAndKeepsHistory(t *testing.T) {
	f := rolledBack(t)
	canary, _ := f.ecoTask(t, true, pgtype.UUID{})
	if e := f.record(t, canary, RunPresetChanges); !e.Stopped {
		t.Fatalf("0%% first pass: %+v", e)
	}
	other := newRunPresetFixture(t, f.db)
	for name, tc := range map[string]struct {
		cohort runpreset.Cohort
		by     pgtype.UUID
		want   error
	}{
		"plain member":        {f.cohort(), f.member, ErrRunPresetRecorder},
		"foreign owner":       {f.cohort(), other.owner, ErrRunPresetRecorder},
		"unstopped cohort":    {other.cohort(), other.owner, ErrRunPresetNotStopped},
		"malformed workspace": {runpreset.Cohort{Workspace: "x"}, f.owner, ErrRunPresetRecorder},
	} {
		if err := ResetRunPresetEcoStop(t.Context(), f.q, tc.cohort, tc.by); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	f.exec(t, `UPDATE member SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2`, f.workspace, f.member)
	if err := ResetRunPresetEcoStop(t.Context(), f.q, f.cohort(), f.member); err != nil {
		t.Fatalf("admin reset: %v", err)
	}
	if err := ResetRunPresetEcoStop(t.Context(), f.q, f.cohort(), f.owner); !errors.Is(err, ErrRunPresetNotStopped) {
		t.Fatalf("second reset: %v", err)
	}
	// The reset clears the stop, not the evidence behind it.
	if got, err := ReserveRunPreset(t.Context(), f.q, f.request(f.task(t), "triage"), f.now); err != nil || got.Tier != "balanced" || got.Reason != "eco_first_pass_below_floor" {
		t.Fatalf("after reset: %+v, %v", got, err)
	}
	f.record(t, canary, RunPresetAccepted)
	if got := f.stops(t); len(got) != 2 || !got[0].reset || got[1].reset || got[1].reason != "first_pass_below_floor" {
		t.Fatalf("stops = %+v", got)
	}
}

func TestRunPresetEcoEvidenceFromARevokedRecorderIsUntrusted(t *testing.T) {
	f := rolledBack(t)
	f.exec(t, `UPDATE member SET role = 'admin' WHERE workspace_id = $1 AND user_id = $2`, f.workspace, f.member)
	canary, _ := f.ecoTask(t, true, pgtype.UUID{})
	if _, err := RecordRunPresetOutcome(t.Context(), f.q, canary, f.member, RunPresetFirstPass); err != nil {
		t.Fatal(err)
	}
	pending, err := ReserveRunPreset(t.Context(), f.q, f.request(f.task(t), "triage"), f.now)
	if err != nil || pending.Tier != "eco" {
		t.Fatalf("pending eco: %+v, %v", pending, err)
	}
	f.exec(t, `UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`, f.workspace, f.member)
	if got, err := ReserveRunPreset(t.Context(), f.q, f.request(f.task(t), "triage"), f.now); err != nil || got.Reason != "eco_quality_evidence_untrusted" {
		t.Fatalf("after demotion: %+v, %v", got, err)
	}
	_, err = FreezeRunPreset(t.Context(), f.q, f.claim(t, pending.TaskID, f.now), true, f.now, f.launchArgs)
	wantEcoRefused(t, err, "eco_quality_evidence_untrusted")
	// Once its cohort has outcomes, a redelivered canary needs them to clear Eco.
	later := f.now.Add(time.Minute)
	_, err = FreezeRunPreset(t.Context(), f.q, f.claim(t, canary, later), true, later, f.launchArgs)
	wantEcoRefused(t, err, "eco_quality_evidence_untrusted")
}

func TestRunPresetEcoStopLeavesOtherCohortsAlone(t *testing.T) {
	f := rolledBack(t)
	other := newRunPresetFixture(t, f.db)
	r := other.request(other.task(t), "triage")
	r.Canary = true
	pending, err := ReserveRunPreset(t.Context(), other.q, r, other.now)
	if err != nil || pending.Tier != "eco" {
		t.Fatalf("other canary: %+v, %v", pending, err)
	}
	canary, _ := f.ecoTask(t, true, pgtype.UUID{})
	f.record(t, canary, RunPresetChanges)
	if a, err := FreezeRunPreset(t.Context(), other.q, other.claim(t, pending.TaskID, other.now), true, other.now, other.launchArgs); err != nil || a == nil || a.Tier != "eco" {
		t.Fatalf("other cohort's canary: %+v, %v", a, err)
	}
	// A stopped cohort cannot take another canary.
	f.exec(t, `DELETE FROM agent_task_run_preset WHERE task_id = $1`, canary)
	second := f.task(t)
	r = f.request(second, "triage")
	r.Canary = true
	if got, err := ReserveRunPreset(t.Context(), f.q, r, f.now); err != nil || got.Tier != "balanced" {
		t.Fatalf("canary of a stopped cohort: %+v, %v", got, err)
	}
}

// A tripping outcome and a pending Eco claim serialize on the cohort: the
// claim waits for the outcome's commit and then sees the stop.
func TestRunPresetOutcomeSerializesWithAPendingEcoClaim(t *testing.T) {
	pool := sharedTestPool(t)
	f := newRunPresetFixture(t, pool)
	t.Cleanup(func() { cleanupRunPresetFixture(pool, f) })
	canary, _ := f.ecoTask(t, true, pgtype.UUID{})
	f.record(t, canary, RunPresetFirstPass)
	pending, err := ReserveRunPreset(t.Context(), f.q, f.request(f.task(t), "triage"), f.now)
	if err != nil || pending.Tier != "eco" {
		t.Fatalf("pending eco: %+v, %v", pending, err)
	}
	recorder, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer recorder.Rollback(t.Context())
	if e, err := RecordRunPresetOutcome(t.Context(), db.New(recorder), canary, f.owner, RunPresetQualityReopen); err != nil || !e.Stopped {
		t.Fatalf("reopen: %+v, %v", e, err)
	}
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			q := db.New(tx)
			if _, err := tx.Exec(t.Context(), `UPDATE agent_task_queue SET status = 'dispatched', dispatched_at = $2 WHERE id = $1`, pending.TaskID, f.now); err != nil {
				return err
			}
			task, err := q.GetAgentTask(t.Context(), pending.TaskID)
			if err != nil {
				return err
			}
			_, err = FreezeRunPreset(t.Context(), q, task, true, f.now, f.launchArgs)
			return err
		})
	}()
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("claim finished before the outcome committed: %v", err)
		default:
		}
		if err := pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
			WHERE l.locktype = 'advisory' AND NOT l.granted AND a.query LIKE '%pg_advisory_xact_lock_shared%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := recorder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantEcoRefused(t, <-done, "eco_quality_stopped")
}
