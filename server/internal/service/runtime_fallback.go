package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	// runtimeFallbackStable is how long a better entry must stay usable before
	// an agent moves back up to it, so a flapping machine cannot pull agents
	// to and fro.
	runtimeFallbackStable = 10 * time.Minute
	// runtimeFallbackAgentTimeout keeps one contended agent from holding up
	// the rest of a sweep.
	runtimeFallbackAgentTimeout = 5 * time.Second
)

// Reasons stored on agent_runtime_move. The first four say why the runtime an
// agent left could not be used.
const (
	RuntimeMoveOffline    = "offline"
	RuntimeMovePaused     = "paused"
	RuntimeMoveRemoved    = "removed"
	RuntimeMoveNoAccess   = "no_access"
	RuntimeMoveRecovered  = "recovered"
	RuntimeMoveManual     = "manual"
	RuntimeMoveOrderSaved = "order_saved"
)

type fallbackEntry = db.ListRuntimeFallbackEntriesRow

// RuntimeFallbackBlocked says why an entry cannot take work now, or "" when it
// can. This is the only trigger for a fallback: a further one, such as a
// provider account that is out of quota, belongs here.
func RuntimeFallbackBlocked(e fallbackEntry) string {
	switch {
	case !e.RuntimePresent:
		return RuntimeMoveRemoved
	case !e.AuthorizerIsMember || !fallbackAccessAllowed(e, db.AgentRuntime{
		OwnerID: e.OwnerID, Visibility: e.Visibility.String, SharedWith: e.SharedWith,
	}):
		return RuntimeMoveNoAccess
	case !e.Online:
		return RuntimeMoveOffline
	case e.Paused:
		return RuntimeMovePaused
	}
	return ""
}

// fallbackAccessAllowed is the identity rule of an automatic move. A sweep has
// no requester, so it acts for the member who saved the entry, and that member
// and the agent's owner must both still be admitted by the runtime.
func fallbackAccessAllowed(e fallbackEntry, rt db.AgentRuntime) bool {
	return RuntimeAllowsUser(rt, e.AuthorizedBy) && RuntimeAllowsUser(rt, e.AgentOwnerID)
}

// planRuntimeFallback picks the entry an agent should move to. entries are in
// order. ok is false when the agent should stay: its runtime is usable and
// nothing better has been stable long enough, no entry is usable, or its
// runtime is not in the order (someone else put it there, and that wins).
func planRuntimeFallback(entries []fallbackEntry, now time.Time) (from, to fallbackEntry, reason string, ok bool) {
	current := -1
	for i, e := range entries {
		if e.RuntimeID == e.CurrentRuntimeID {
			current = i
		}
	}
	if current < 0 {
		return from, to, "", false
	}
	from = entries[current]
	blocked := RuntimeFallbackBlocked(from)
	for i, e := range entries {
		if i == current {
			if blocked == "" {
				break // only a better entry replaces a usable one
			}
			continue
		}
		if RuntimeFallbackBlocked(e) != "" {
			continue
		}
		if blocked != "" {
			return from, e, blocked, true
		}
		if e.Healthy && now.Sub(e.HealthChangedAt.Time) >= runtimeFallbackStable {
			return from, e, RuntimeMoveRecovered, true
		}
	}
	return from, to, "", false
}

// RunRuntimeFallback records, for every agent that has an ordered runtime list
// and should run elsewhere, the move it would make. It changes no agent yet.
// It returns how many entries it read and how many moves it recorded.
func (s *TaskService) RunRuntimeFallback(ctx context.Context) (candidates, recorded int, err error) {
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	rows, err := s.Queries.ListRuntimeFallbackEntries(ctx, pgtype.UUID{})
	if err != nil {
		return 0, 0, fmt.Errorf("list runtime fallback entries: %w", err)
	}
	for start := 0; start < len(rows); {
		end := start
		for end < len(rows) && rows[end].AgentID == rows[start].AgentID {
			end++
		}
		did, err := s.fallbackAgent(ctx, rows[start:end], now)
		if err != nil {
			slog.Warn("runtime fallback: agent failed", "agent_id", util.UUIDToString(rows[start].AgentID), "error", err)
		} else if did {
			recorded++
		}
		start = end
	}
	return len(rows), recorded, nil
}

func (s *TaskService) fallbackAgent(ctx context.Context, entries []fallbackEntry, now time.Time) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, runtimeFallbackAgentTimeout)
	defer cancel()
	for i := range entries {
		e := &entries[i]
		if healthy := RuntimeFallbackBlocked(*e) == ""; healthy != e.Healthy {
			e.Healthy, e.HealthChangedAt = healthy, pgtype.Timestamptz{Time: now, Valid: true}
			if err := s.Queries.SetRuntimeFallbackHealth(ctx, db.SetRuntimeFallbackHealthParams{
				AgentID: e.AgentID, RuntimeID: e.RuntimeID, Healthy: healthy, ChangedAt: e.HealthChangedAt,
			}); err != nil {
				return false, fmt.Errorf("record health: %w", err)
			}
		}
	}
	from, to, reason, ok := planRuntimeFallback(entries, now)
	if !ok {
		return false, nil
	}
	move := db.InsertRuntimeMoveParams{
		AgentID: from.AgentID, WorkspaceID: from.WorkspaceID, CreatedAt: pgtype.Timestamptz{Time: now, Valid: true},
		FromRuntimeID: from.RuntimeID, ToRuntimeID: to.RuntimeID, Reason: reason,
	}
	if held, err := runtimeFallbackHeld(ctx, s.Queries, from.AgentID); err != nil || held {
		return false, err
	}
	last, err := s.Queries.GetLastRuntimeMove(ctx, db.GetLastRuntimeMoveParams{AgentID: from.AgentID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("get last move: %w", err)
	}
	// One record per outage, not one per sweep.
	if err == nil && !last.Applied && last.ToRuntimeID == to.RuntimeID && last.Reason == reason &&
		!last.CreatedAt.Time.Before(from.HealthChangedAt.Time) && !last.CreatedAt.Time.Before(to.HealthChangedAt.Time) {
		return false, nil
	}
	slog.Info("runtime fallback: would move agent (log only)", runtimeMoveAttrs(move)...)
	return true, s.Queries.InsertRuntimeMove(ctx, move)
}

// runtimeFallbackHeld reports whether a person changed the runtime by hand
// since the order was last saved. That choice stands until they save again.
func runtimeFallbackHeld(ctx context.Context, q *db.Queries, agentID pgtype.UUID) (bool, error) {
	last, err := q.GetLastRuntimeMove(ctx, db.GetLastRuntimeMoveParams{AgentID: agentID, AppliedOnly: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil && last.Reason == RuntimeMoveManual, err
}

func runtimeMoveAttrs(m db.InsertRuntimeMoveParams) []any {
	return []any{
		"agent_id", util.UUIDToString(m.AgentID), "from_runtime_id", util.UUIDToString(m.FromRuntimeID),
		"to_runtime_id", util.UUIDToString(m.ToRuntimeID), "reason", m.Reason,
	}
}
