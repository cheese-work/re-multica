package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// ErrRunHasFollowUp refuses a hand-over when the agent's next run on the issue
// is queued already.
var ErrRunHasFollowUp = errors.New("the agent's next run on the issue is already queued")

// errTakeoverDeclined undoes the request to finish: nothing would take over.
var errTakeoverDeclined = errors.New("the run that takes over was not admitted")

type handOverKey struct{}

type handOver struct {
	run db.AgentTaskQueue
	ask func(*db.Queries) error
}

func handOverFrom(ctx context.Context) *handOver {
	h, _ := ctx.Value(handOverKey{}).(*handOver)
	return h
}

// HandOverRun queues a rerun behind a running run and asks that run to finish,
// both or neither. Unlike a rerun by hand it replaces no queued work. ask is
// skipped when the run was asked before.
func (s *TaskService) HandOverRun(ctx context.Context, run db.AgentTaskQueue, actorUserID pgtype.UUID, ask func(*db.Queries) error) (*db.AgentTaskQueue, error) {
	ctx = context.WithValue(ctx, handOverKey{}, &handOver{run: run, ask: ask})
	return s.RerunIssue(ctx, run.IssueID, run.ID, pgtype.UUID{}, actorUserID, true, nil)
}

// createTakeover locks the run before the insert locks the agent, the order of a
// failure report that queues a retry.
func (s *TaskService) createTakeover(ctx context.Context, h *handOver, create func(*db.Queries) (db.AgentTaskQueue, error)) (task db.AgentTaskQueue, err error) {
	err = s.runInTx(ctx, func(q *db.Queries) error {
		if _, err := q.LockRunForHandOver(ctx, h.run.ID); err != nil {
			return fmt.Errorf("lock running run: %w", err)
		}
		// ask locks the issue, which admission locks after its own locks.
		if err := lockRunAdmission(ctx, q, h.run.IssueID, h.run.AgentID); err != nil {
			return err
		}
		state, err := q.GetRunHandOverState(ctx, h.run.ID)
		if err != nil {
			return err
		}
		if state.HasPending {
			return ErrRunHasFollowUp
		}
		if !state.Asked {
			if err := h.ask(q); err != nil {
				return fmt.Errorf("ask the run to finish: %w", err)
			}
		}
		if task, err = create(q); err == nil && !task.ID.Valid {
			err = errTakeoverDeclined
		}
		return err
	})
	return task, err
}
