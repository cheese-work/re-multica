package draftcapacity

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	limit           = 10
	maxInventoryAge = time.Minute
)

var (
	ErrFull      = errors.New("project already has ten open or reserved drafts")
	ErrPending   = errors.New("draft creation outcome is pending reconciliation")
	ErrInventory = errors.New("complete, fresh draft inventory is unavailable")
)

type Scope struct {
	Workspace uuid.UUID
	Project   uuid.UUID
	Task      uuid.UUID
}

// Ref identifies a proposed PR by its base repository and case-sensitive refs.
// Head includes the GitHub owner prefix.
type Ref struct {
	Repo string
	Head string
	Base string
}

type PullRequest struct {
	Repo   string
	Number int32
}

type Pending struct {
	ID uuid.UUID
	Ref
}

// Inventory covers all active repositories for one project. OpenDrafts includes
// only PRs attributed to that project, including drafts linked to held or
// blocked issues. A partial or ambiguous read must return an error instead.
// Observed records positive GitHub proof tying a reservation to a specific
// PR, including one already ready or closed. Absence is an unknown outcome.
type Inventory struct {
	ReadStarted time.Time
	OpenDrafts  []PullRequest
	Observed    map[uuid.UUID]int32
	Archived    map[string]bool
}

type Result struct {
	Reservation uuid.UUID // The caller may attempt one create.
	ExistingPR  int32     // The caller should return this PR without creating again.
}

type Store struct {
	DB interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	}
}

// Reserve serializes the snapshot and reservation by workspace and project.
// The GitHub create begins only after this transaction commits.
func (s Store) Reserve(ctx context.Context, scope Scope, ref Ref, read func(context.Context, []Pending) (Inventory, error)) (Result, error) {
	ref.Repo = strings.ToLower(ref.Repo)
	if scope.Workspace == uuid.Nil || scope.Project == uuid.Nil || ref.Repo == "" || ref.Head == "" || ref.Base == "" {
		return Result{}, ErrInventory
	}
	tx, err := s.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := lockScope(ctx, tx, scope); err != nil {
		return Result{}, err
	}

	// Follow workspace teardown's write fence and keep the project alive until
	// the reservation commits. The GitHub inventory reader needs a bounded context.
	var current uuid.UUID
	if err := tx.QueryRow(ctx, "SELECT id FROM workspace WHERE id=$1 FOR KEY SHARE", scope.Workspace).Scan(&current); err != nil {
		return Result{}, err
	}
	if err := tx.QueryRow(ctx, "SELECT id FROM project WHERE workspace_id=$1 AND id=$2 FOR KEY SHARE", scope.Workspace, scope.Project).Scan(&current); err != nil {
		return Result{}, err
	}

	rows, err := tx.Query(ctx, `SELECT id, repo, head_ref, base_ref, pr_number FROM draft_pr_reservation
		WHERE workspace_id=$1 AND project_id=$2 AND (pr_number IS NULL OR (repo, head_ref, base_ref)=($3,$4,$5))`,
		scope.Workspace, scope.Project, ref.Repo, ref.Head, ref.Base)
	if err != nil {
		return Result{}, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		Pending
		Number *int32
	}])
	if err != nil {
		return Result{}, err
	}
	pending := make([]Pending, 0, len(items))
	for _, item := range items {
		if item.Number != nil {
			return Result{ExistingPR: *item.Number}, nil
		}
		pending = append(pending, item.Pending)
	}
	var existing int32
	inventory, err := read(ctx, pending)
	if err != nil {
		return Result{}, fmt.Errorf("%w: %w", ErrInventory, err)
	}
	age := time.Since(inventory.ReadStarted)
	if age < 0 || age > maxInventoryAge {
		return Result{}, ErrInventory
	}

	drafts := make(map[PullRequest]struct{}, len(inventory.OpenDrafts))
	for _, pr := range inventory.OpenDrafts {
		if pr.Repo == "" || pr.Number <= 0 {
			return Result{}, ErrInventory
		}
		pr.Repo = strings.ToLower(pr.Repo)
		drafts[pr] = struct{}{}
	}
	outstanding := 0
	retryPending := false
	for _, item := range pending {
		number := inventory.Observed[item.ID]
		if number <= 0 {
			if !inventory.Archived[item.Repo] {
				outstanding++
			}
			retryPending = retryPending || item.Ref == ref
			continue
		}
		if _, err := tx.Exec(ctx, "UPDATE draft_pr_reservation SET pr_number=$2 WHERE id=$1", item.ID, number); err != nil {
			return Result{}, err
		}
		if item.Ref == ref {
			existing = number
		}
	}

	var result Result
	var refusal error
	switch {
	case existing > 0:
		result.ExistingPR = existing
	case inventory.Archived[ref.Repo]:
		refusal = ErrInventory
	case retryPending:
		refusal = ErrPending
	case len(drafts)+outstanding >= limit:
		refusal = ErrFull
	default:
		result.Reservation = uuid.New()
		if _, err := tx.Exec(ctx, `INSERT INTO draft_pr_reservation
			(id, workspace_id, project_id, repo, head_ref, base_ref, task_id) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			result.Reservation, scope.Workspace, scope.Project, ref.Repo, ref.Head, ref.Base, scope.Task); err != nil {
			return Result{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Result{}, err
	}
	return result, refusal
}

// ReleaseRejected releases only an attempt that definitively did not create
// a PR. A timeout or generic process failure must leave the reservation intact.
func (s Store) ReleaseRejected(ctx context.Context, scope Scope, id uuid.UUID) error {
	tx, err := s.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := lockScope(ctx, tx, scope); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM draft_pr_reservation
		WHERE workspace_id=$1 AND project_id=$2 AND id=$3 AND task_id=$4 AND pr_number IS NULL`,
		scope.Workspace, scope.Project, id, scope.Task); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lockScope(ctx context.Context, tx pgx.Tx, scope Scope) error {
	key := "draft-pr/" + scope.Workspace.String() + "/" + scope.Project.String()
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", key)
	return err
}
