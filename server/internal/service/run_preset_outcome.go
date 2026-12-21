package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/runpreset"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Outcomes of a claimed Eco task. The first decision on its issue, the
// logical task, counts once; accepted follows changes, quality_reopen follows
// an acceptance.
const (
	RunPresetFirstPass     = "first_pass"
	RunPresetChanges       = "changes"
	RunPresetAccepted      = "accepted"
	RunPresetQualityReopen = "quality_reopen"
)

var (
	ErrRunPresetOutcome    = errors.New("outcome cannot be recorded for this task")
	ErrRunPresetRecorder   = errors.New("only a workspace owner or admin may record outcomes or reset an Eco stop")
	ErrRunPresetNotStopped = errors.New("eco cohort is not stopped")
)

// RecordRunPresetOutcome records one trusted outcome of a claimed Eco task
// in q's transaction and returns its cohort's evidence. From the first
// decision, evidence that crosses a quality limit persists a stop for the
// cohort; only ResetRunPresetEcoStop clears it. Reservations, attempts and
// other cohorts are untouched.
func RecordRunPresetOutcome(ctx context.Context, q *db.Queries, taskID, recorder pgtype.UUID, outcome string) (runpreset.Evidence, error) {
	s, err := q.GetRunPresetOutcomeScope(ctx, taskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return runpreset.Evidence{}, ErrRunPresetOutcome
	} else if err != nil {
		return runpreset.Evidence{}, fmt.Errorf("get outcome scope: %w", err)
	}
	p := s.AgentTaskRunPreset
	if p.Tier != string(runpreset.Eco) || !s.Claimed {
		return runpreset.Evidence{}, ErrRunPresetOutcome
	}
	if err := requireRunPresetAdmin(ctx, q, recorder, p.WorkspaceID); err != nil {
		return runpreset.Evidence{}, err
	}
	c := reservedCohort(p)
	if err := q.LockRunPresetCohort(ctx, c.Key()); err != nil {
		return runpreset.Evidence{}, fmt.Errorf("lock cohort: %w", err)
	}
	kinds, err := q.ListRunPresetOutcomeKinds(ctx, db.ListRunPresetOutcomeKindsParams{Cohort: c.Key(), IssueID: p.IssueID})
	if err != nil {
		return runpreset.Evidence{}, fmt.Errorf("list outcomes: %w", err)
	}
	first, decided := outcome == RunPresetFirstPass || outcome == RunPresetChanges, slices.Contains(kinds, "decision")
	write := map[string][]string{RunPresetFirstPass: {"decision", "accepted"}, RunPresetChanges: {"decision"}}[outcome]
	switch {
	case first && decided:
		write = nil
	case outcome == RunPresetAccepted && decided || outcome == RunPresetQualityReopen && slices.Contains(kinds, "accepted"):
		write = []string{outcome}
	case !first:
		return runpreset.Evidence{}, ErrRunPresetOutcome
	}
	for _, kind := range write {
		if err := q.CreateRunPresetOutcome(ctx, db.CreateRunPresetOutcomeParams{
			Cohort: c.Key(), IssueID: p.IssueID, Kind: kind, FirstPass: kind == "decision" && outcome == RunPresetFirstPass,
			TaskID: p.TaskID, WorkspaceID: p.WorkspaceID, RecordedBy: recorder,
		}); err != nil {
			return runpreset.Evidence{}, fmt.Errorf("record outcome: %w", err)
		}
	}
	e, err := cohortEvidence(ctx, q, c)
	if err != nil {
		return runpreset.Evidence{}, err
	}
	if why := e.Trip(); why != "" && !e.Stopped {
		if err := q.CreateRunPresetEcoStop(ctx, db.CreateRunPresetEcoStopParams{Cohort: c.Key(), WorkspaceID: p.WorkspaceID, Reason: why}); err != nil {
			return runpreset.Evidence{}, fmt.Errorf("stop eco: %w", err)
		}
		e.Stopped = true
	}
	return *e, nil
}

// ResetRunPresetEcoStop clears a cohort's active Eco stop for a workspace
// owner or admin, keeping the stop as history. Eco still needs evidence that
// clears it; the next outcome that crosses a limit stops it again.
func ResetRunPresetEcoStop(ctx context.Context, q *db.Queries, c runpreset.Cohort, resetter pgtype.UUID) error {
	workspace, _ := parseUUIDValue(c.Workspace) // a malformed one has no members
	if err := requireRunPresetAdmin(ctx, q, resetter, workspace); err != nil {
		return err
	}
	if err := q.LockRunPresetCohort(ctx, c.Key()); err != nil {
		return fmt.Errorf("lock cohort: %w", err)
	}
	n, err := q.ResetRunPresetEcoStop(ctx, db.ResetRunPresetEcoStopParams{ResetBy: resetter, Cohort: c.Key()})
	if err != nil {
		return fmt.Errorf("reset eco stop: %w", err)
	} else if n == 0 {
		return ErrRunPresetNotStopped
	}
	return nil
}

// ecoEvidence reads the Eco cohort a routine task would join; nil when the
// work or policy has no Eco cohort.
func ecoEvidence(ctx context.Context, q *db.Queries, d runpreset.Document, a db.Agent, markers []string) (*runpreset.Evidence, error) {
	work, err := runpreset.Classify(markers)
	eco, offered := d.Tiers[runpreset.Eco]
	if err != nil || work != runpreset.Routine || !offered {
		return nil, nil
	}
	return cohortEvidence(ctx, q, runpreset.Cohort{Workspace: uuidString(a.WorkspaceID), Agent: uuidString(a.ID),
		Runtime: uuidString(a.RuntimeID), Work: work, Policy: d.Revision, Revision: eco.Revision})
}

// ecoClaimState rechecks a pending Eco reservation against its cohort's
// current evidence. The canary is the one Eco run allowed while its cohort
// has no outcome and no stop.
func ecoClaimState(ctx context.Context, q *db.Queries, row db.AgentTaskRunPreset) (string, error) {
	c := reservedCohort(row)
	e, err := cohortEvidence(ctx, q, c)
	if err != nil {
		return "", err
	} else if why := runpreset.EcoBlock(c, e); why != "" && !(row.CanaryCohort.Valid && *e == runpreset.Evidence{Cohort: c}) {
		return "eco_" + why, nil
	}
	return "active", nil
}

// cohortEvidence reads under the shared cohort lock, so an outcome and the
// stop it trips are seen together or not at all.
func cohortEvidence(ctx context.Context, q *db.Queries, c runpreset.Cohort) (*runpreset.Evidence, error) {
	if err := q.LockRunPresetCohortShared(ctx, c.Key()); err != nil {
		return nil, fmt.Errorf("lock cohort: %w", err)
	}
	r, err := q.GetRunPresetEcoEvidence(ctx, c.Key())
	if err != nil {
		return nil, fmt.Errorf("get eco evidence: %w", err)
	}
	return &runpreset.Evidence{
		Cohort: c, FirstDecisions: int(r.FirstDecisions), FirstPassAccepts: int(r.FirstPassAccepts),
		Accepted: int(r.Accepted), QualityReopens: int(r.QualityReopens), Untrusted: int(r.Untrusted), Stopped: r.Stopped,
	}, nil
}

func reservedCohort(p db.AgentTaskRunPreset) runpreset.Cohort {
	return runpreset.Cohort{
		Workspace: uuidString(p.WorkspaceID), Agent: uuidString(p.AgentID), Runtime: uuidString(p.RuntimeID),
		Work: runpreset.Work(p.Work), Policy: p.PolicyRevision, Revision: p.PresetRevision,
	}
}

// requireRunPresetAdmin holds the user's workspace role until commit and
// requires owner or admin.
func requireRunPresetAdmin(ctx context.Context, q *db.Queries, user, workspace pgtype.UUID) error {
	admin, _, err := selectorRights(q.LockMemberForRunPreset(ctx, db.LockMemberForRunPresetParams{UserID: user, WorkspaceID: workspace}))
	if err != nil {
		return err
	} else if !admin {
		return ErrRunPresetRecorder
	}
	return nil
}
