package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const estimateIssueDeadline = `
WITH samples AS (
    SELECT done.assignee_id, done.priority,
           EXTRACT(epoch FROM done.status_changed_at - done.first_executed_at)::float8 AS seconds
    FROM issue done
    LEFT JOIN issue_status s ON s.workspace_id = done.workspace_id AND s.key = done.status
    WHERE done.workspace_id = $1 AND (done.status = 'done' OR s.category = 'done')
      AND done.status_changed_at >= now() - interval '14 days'
      AND done.first_executed_at < done.status_changed_at
), cohorts AS (
    SELECT 1 AS rank, 'agent and priority' AS basis, 8 AS minimum, count(*) AS n,
           percentile_cont(0.8) WITHIN GROUP (ORDER BY seconds) AS seconds
    FROM samples WHERE assignee_id = $3 AND priority = $4
    UNION ALL
    SELECT 2, 'agent', 8, count(*), percentile_cont(0.8) WITHIN GROUP (ORDER BY seconds)
    FROM samples WHERE assignee_id = $3
    UNION ALL
    SELECT 3, 'workspace', 1, count(*), percentile_cont(0.8) WITHIN GROUP (ORDER BY seconds)
    FROM samples
), estimate AS (
    SELECT (clock_timestamp() AT TIME ZONE 'UTC') + make_interval(secs => seconds) AS due,
           '14-day first-run-to-done p80 (' || basis || '; ' || n || ' issues)' AS basis
    FROM cohorts WHERE n >= minimum ORDER BY rank LIMIT 1
), changed AS (
    UPDATE issue i SET due_date = estimate.due::date, updated_at = now()
    FROM estimate
    WHERE i.workspace_id = $1 AND i.id = $2 AND i.assignee_type = 'agent'
      AND i.assignee_id = $3 AND i.status = $5 AND i.due_date IS NULL
    RETURNING i.id, i.workspace_id, i.due_date, estimate.due, estimate.basis
), stored AS (
    INSERT INTO issue_deadline (issue_id, workspace_id, due_time, basis, member_set)
    SELECT id, workspace_id, due::time, basis, false FROM changed
    RETURNING due_time, basis
)
SELECT due_date, (due AT TIME ZONE 'UTC'), stored.basis FROM changed CROSS JOIN stored
`

// claimIssueDeadline loads an existing deadline or records a first estimate.
// The compare-and-set only fills a missing date for the same owner and step.
func (h *Handler) claimIssueDeadline(ctx context.Context, issue db.Issue, taskAgent pgtype.UUID) (string, string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	eligible := issue.AssigneeType.String == "agent" && issue.AssigneeID == taskAgent &&
		issuestatus.Category(ctx, h.Queries, issue.WorkspaceID, issue.Status) == issuestatus.CategoryStarted
	if !issue.DueDate.Valid && eligible {
		var due time.Time
		var basis string
		err := h.DB.QueryRow(ctx, estimateIssueDeadline, issue.WorkspaceID, issue.ID, taskAgent, issue.Priority, issue.Status).
			Scan(&issue.DueDate, &due, &basis)
		if err == nil {
			return due.UTC().Format(time.RFC3339), basis
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("could not estimate issue deadline", "issue_id", issue.ID, "error", err)
		}
	}
	const read = `
SELECT i.due_date, (i.due_date + d.due_time) AT TIME ZONE 'UTC', COALESCE(d.basis, '')
FROM issue i LEFT JOIN issue_deadline d ON d.issue_id = i.id AND d.workspace_id = i.workspace_id
WHERE i.workspace_id = $1 AND i.id = $2 AND i.due_date IS NOT NULL`
	var date pgtype.Date
	var due pgtype.Timestamptz
	var basis string
	if err := h.DB.QueryRow(ctx, read, issue.WorkspaceID, issue.ID).Scan(&date, &due, &basis); err == nil {
		if due.Valid {
			return due.Time.UTC().Format(time.RFC3339), basis
		}
		return *dateToPtr(date), basis
	}
	if date := dateToPtr(issue.DueDate); date != nil {
		return *date, ""
	}
	if eligible {
		return "", "no deadline estimate available from the 14-day history"
	}
	return "", ""
}

type deadlineEdit struct {
	present  bool
	instant  time.Time
	basis    string
	member   pgtype.UUID
	previous pgtype.Timestamptz
}

func prepareDeadlineEdit(value *string, raw map[string]json.RawMessage) (pgtype.Date, deadlineEdit, error) {
	var date pgtype.Date
	_, present := raw["due_date"]
	edit := deadlineEdit{present: present}
	if basis, ok := raw["deadline_basis"]; ok {
		if err := json.Unmarshal(basis, &edit.basis); err != nil {
			return date, edit, err
		}
		edit.basis = strings.Join(strings.Fields(edit.basis), " ")
		if !present || len(edit.basis) > 500 {
			return date, edit, errors.New("deadline_basis requires due_date and accepts up to 500 bytes")
		}
	}
	if value == nil || *value == "" {
		return date, edit, nil
	}
	instant, err := time.Parse(time.RFC3339, *value)
	if err == nil {
		edit.instant = instant.UTC()
		date = pgtype.Date{Time: edit.instant.Truncate(24 * time.Hour), Valid: true}
		return date, edit, nil
	}
	day, err := time.Parse(time.DateOnly, *value)
	if err != nil {
		return date, edit, errors.New("invalid due_date, expected YYYY-MM-DD or RFC3339")
	}
	return pgtype.Date{Time: day, Valid: true}, edit, nil
}

type deadlineEditKey struct{}

var errDeadlineProtected = errors.New("this issue's due date was set by a person")
var errDeadlineBasisRequired = errors.New("include a deadline reason with --deadline-basis")

func validateDeadlineEdit(ctx context.Context, tx pgx.Tx, current db.Issue, edit *deadlineEdit) error {
	actor, _ := ctx.Value(wakeupActorKey{}).(wakeupActor)
	if !edit.present {
		return nil
	}
	if current.DueDate.Valid {
		var protected bool
		err := tx.QueryRow(ctx, `
SELECT COALESCE(d.member_set, true), COALESCE(i.due_date+d.due_time,(i.due_date+1)::timestamp) AT TIME ZONE 'UTC'
FROM issue i LEFT JOIN issue_deadline d ON d.issue_id=i.id AND d.workspace_id=i.workspace_id
WHERE i.id=$1 AND i.workspace_id=$2
`, current.ID, current.WorkspaceID).Scan(&protected, &edit.previous)
		if err != nil {
			return err
		}
		if protected && actor.kind == "agent" {
			return errDeadlineProtected
		}
	}
	if actor.kind != "agent" {
		return nil
	}
	if edit.basis == "" || !edit.instant.After(time.Now()) {
		return errDeadlineBasisRequired
	}
	return nil
}

func storeDeadlineEdit(ctx context.Context, tx pgx.Tx, issue db.Issue, edit deadlineEdit) error {
	if !edit.present {
		return nil
	}
	if edit.previous.Valid && !edit.previous.Time.After(time.Now()) && issue.DueDate.Valid {
		newDue := edit.instant
		if newDue.IsZero() {
			newDue = issue.DueDate.Time.AddDate(0, 0, 1)
		}
		if slip := newDue.Sub(edit.previous.Time); slip > 0 {
			details, _ := json.Marshal(map[string]any{"slip_seconds": slip.Seconds()})
			actor, _ := ctx.Value(wakeupActorKey{}).(wakeupActor)
			if _, err := db.New(tx).CreateActivity(ctx, db.CreateActivityParams{
				WorkspaceID: issue.WorkspaceID, IssueID: issue.ID, Action: "deadline_slipped",
				ActorType: pgtype.Text{String: actor.kind, Valid: actor.kind != ""}, ActorID: parseUUID(actor.id), Details: details,
			}); err != nil {
				return err
			}
		}
	}
	if !issue.DueDate.Valid || edit.instant.IsZero() {
		if _, err := tx.Exec(ctx, `
UPDATE issue_wakeup w SET enabled=false, disabled_at=now(), next_fire_at=NULL, revision=w.revision+1
FROM issue_deadline d WHERE d.workspace_id=$1 AND d.issue_id=$2 AND d.wakeup_id=w.id AND d.due_time IS NOT NULL
`, issue.WorkspaceID, issue.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM issue_deadline WHERE issue_id=$1 AND workspace_id=$2 AND (due_time IS NOT NULL OR NOT $3)", issue.ID, issue.WorkspaceID, issue.DueDate.Valid); err != nil {
			return err
		}
		return armIssueDeadline(ctx, tx, issue.WorkspaceID, issue.ID, edit.member)
	}
	actor, _ := ctx.Value(wakeupActorKey{}).(wakeupActor)
	_, err := tx.Exec(ctx, `
WITH previous AS (
    SELECT wakeup_id FROM issue_deadline
    WHERE issue_id=$1 AND workspace_id=$2 AND due_time IS DISTINCT FROM ($3::timestamptz AT TIME ZONE 'UTC')::time
), retired AS (
    UPDATE issue_wakeup w SET enabled=false, disabled_at=now(), next_fire_at=NULL, revision=w.revision+1
    FROM previous p WHERE p.wakeup_id=w.id
)
INSERT INTO issue_deadline (issue_id, workspace_id, due_time, basis, member_set)
VALUES ($1, $2, ($3::timestamptz AT TIME ZONE 'UTC')::time, $4, $5)
ON CONFLICT (issue_id) DO UPDATE
SET due_time=EXCLUDED.due_time, basis=EXCLUDED.basis, member_set=EXCLUDED.member_set,
    wakeup_id=CASE WHEN issue_deadline.due_time IS DISTINCT FROM EXCLUDED.due_time THEN NULL ELSE issue_deadline.wakeup_id END
`, issue.ID, issue.WorkspaceID, edit.instant, edit.basis, actor.kind != "agent")
	if err != nil {
		return fmt.Errorf("store issue deadline: %w", err)
	}
	return armIssueDeadline(ctx, tx, issue.WorkspaceID, issue.ID, edit.member)
}

func (h *Handler) fillIssueDeadlineTimes(ctx context.Context, workspace pgtype.UUID, responses []IssueResponse) {
	byID := make(map[pgtype.UUID]*IssueResponse)
	ids := make([]pgtype.UUID, 0, len(responses))
	for i := range responses {
		if responses[i].DueDate != nil {
			id := parseUUID(responses[i].ID)
			ids = append(ids, id)
			byID[id] = &responses[i]
		}
	}
	if len(ids) == 0 {
		return
	}
	rows, err := h.DB.Query(ctx, `
SELECT i.id, (i.due_date + d.due_time) AT TIME ZONE 'UTC'
FROM issue i JOIN issue_deadline d ON d.issue_id=i.id AND d.workspace_id=i.workspace_id
WHERE i.workspace_id=$1 AND i.id=ANY($2) AND i.due_date IS NOT NULL AND d.due_time IS NOT NULL
`, workspace, ids)
	if err != nil {
		slog.Warn("could not load issue deadline times", "error", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id pgtype.UUID
		var instant time.Time
		if err := rows.Scan(&id, &instant); err != nil {
			slog.Warn("could not read issue deadline time", "error", err)
			return
		}
		date := instant.UTC().Format(time.RFC3339)
		byID[id].DueDate = &date
	}
}

// armIssueDeadline wakes through the ordinary one-shot dispatcher. The issue
// row lock serializes creation with deadline writes and competing claims.
func armIssueDeadline(ctx context.Context, tx pgx.Tx, workspace, issueID, member pgtype.UUID) error {
	if !member.Valid {
		return nil
	}
	_, err := tx.Exec(ctx, `
WITH active AS (
    SELECT i.id, i.workspace_id, i.assignee_id, i.due_date
    FROM issue i
    LEFT JOIN issue_status s ON s.workspace_id=i.workspace_id AND s.key=i.status
    WHERE i.workspace_id=$1 AND i.id=$2 AND i.assignee_type='agent' AND i.assignee_id IS NOT NULL
      AND i.due_date IS NOT NULL AND i.status NOT IN ('backlog','todo','done','cancelled')
      AND COALESCE(s.category,'started') NOT IN ('unstarted','done','closed')
    FOR UPDATE OF i
), retargeted AS (
    UPDATE issue_wakeup w
    SET agent_id=i.assignee_id, created_by=$3, enabled=true, disabled_at=NULL, revision=w.revision+1,
        next_fire_at=COALESCE(i.due_date+d.due_time,(i.due_date+1)::timestamp) AT TIME ZONE 'UTC'
    FROM issue_deadline d JOIN active i ON i.id=d.issue_id AND i.workspace_id=d.workspace_id
    WHERE w.id=d.wakeup_id AND w.last_task_id IS NULL AND w.agent_id<>i.assignee_id
), created AS (
    INSERT INTO issue_deadline (issue_id,workspace_id,basis,member_set,wakeup_id)
    SELECT id,workspace_id,'',true,gen_random_uuid() FROM active
    ON CONFLICT (issue_id) DO UPDATE SET wakeup_id=gen_random_uuid()
    WHERE issue_deadline.wakeup_id IS NULL
    RETURNING issue_id,workspace_id,due_time,wakeup_id
)
INSERT INTO issue_wakeup (id,workspace_id,issue_id,agent_id,created_by,instruction,kind,mode,next_fire_at)
SELECT d.wakeup_id,d.workspace_id,d.issue_id,i.assignee_id,$3,
       'The issue deadline passed. Update it with a reason or deliver the smallest complete result. Keep the usual gates.',
       'at','once',COALESCE(i.due_date+d.due_time,(i.due_date+1)::timestamp) AT TIME ZONE 'UTC'
FROM created d JOIN active i ON i.id=d.issue_id
`, workspace, issueID, member)
	return err
}

func (h *Handler) armClaimIssueDeadline(ctx context.Context, issue db.Issue, member pgtype.UUID) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := h.TxStarter.Begin(ctx)
	if err == nil {
		defer tx.Rollback(ctx)
		err = armIssueDeadline(ctx, tx, issue.WorkspaceID, issue.ID, member)
		if err == nil {
			err = tx.Commit(ctx)
		}
	}
	if err != nil {
		slog.Warn("could not schedule issue deadline wake", "issue_id", issue.ID, "error", err)
	}
}
