package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/agentsecret"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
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

// Reasons stored on agent_runtime_move.
const (
	RuntimeMoveOffline      = "offline"
	RuntimeMovePaused       = "paused"
	RuntimeMoveExhausted    = "exhausted"
	RuntimeMoveProviderHeld = "provider_held"
	RuntimeMoveCacheHeld    = "cache_held"
	RuntimeMoveRemoved      = "removed"
	RuntimeMoveNoAccess     = "no_access"
	RuntimeMoveRecovered    = "recovered"
	RuntimeMoveManual       = "manual"
	RuntimeMoveOrderSaved   = "order_saved"
)

var (
	errFallbackStale = errors.New("the agent or runtime changed since the move was planned")
	errFallbackBusy  = errors.New("a dispatched task has not started yet")
)

type fallbackEntry = db.ListRuntimeFallbackEntriesRow

// RuntimeFallbackBlocked says why an entry cannot take work now, or "" when it
// can. This is the only trigger for a fallback.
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
	case e.Exhausted:
		return RuntimeMoveExhausted
	case e.ProviderHeld:
		return RuntimeMoveProviderHeld
	case e.CacheHeld:
		return RuntimeMoveCacheHeld
	case e.LimitMode != "":
		return "provider_" + e.LimitMode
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
	saver := -1
	for i, e := range entries {
		if i == current {
			if blocked == "" {
				break // only a better entry replaces a usable one
			}
			continue
		}
		if from.LimitMode != "" && (e.QuotaCapped || (e.Provider != "claude" && e.Provider != "codex")) {
			continue
		}
		if why := RuntimeFallbackBlocked(e); why != "" {
			if why == "provider_saver" && !e.BrakeHeld && saver < 0 && (from.LimitMode != "stop" || e.Provider != from.Provider) {
				saver = i
			}
			continue
		}
		// A saver can still serve priority work. Wait for a preferred entry
		// that recovered later, but leave immediately on a new limit.
		returning := blocked == "provider_saver" && i < current &&
			e.HealthChangedAt.Time.After(from.HealthChangedAt.Time)
		if blocked != "" && !returning {
			return from, e, blocked, true
		}
		if e.Healthy && now.Sub(e.HealthChangedAt.Time) >= runtimeFallbackStable {
			return from, e, RuntimeMoveRecovered, true
		}
	}
	// A saver can serve priority work when the current runtime admits nothing.
	// A saver already admitting priority work stays put while both are limited.
	if saver >= 0 && blocked != "" && (blocked != "provider_saver" || from.BrakeHeld) {
		return from, entries[saver], blocked, true
	}
	return from, to, "", false
}

// RunRuntimeFallback moves every agent that has an ordered runtime list and
// should run elsewhere. In a workspace without runtime_fallback_enabled it only
// records the move it would make. It returns how many entries it read and how
// many agents it moved.
func (s *TaskService) RunRuntimeFallback(ctx context.Context) (candidates, moved int, err error) {
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	rows, err := s.Queries.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{Now: pgtype.Timestamptz{Time: now, Valid: true}})
	if err != nil {
		return 0, 0, fmt.Errorf("list runtime fallback entries: %w", err)
	}
	for start := 0; start < len(rows); {
		end := start
		for end < len(rows) && rows[end].AgentID == rows[start].AgentID {
			end++
		}
		did, err := s.fallbackAgent(ctx, rows[start:end], now)
		switch {
		case errors.Is(err, errFallbackBusy), errors.Is(err, errFallbackStale):
			slog.Debug("runtime fallback: move postponed", "agent_id", util.UUIDToString(rows[start].AgentID), "reason", err)
		case err != nil:
			slog.Warn("runtime fallback: agent failed", "agent_id", util.UUIDToString(rows[start].AgentID), "error", err)
		case did:
			moved++
		}
		start = end
	}
	s.noticeExhaustedProviders(ctx, rows)
	if err := s.noticeRuntimeStalls(ctx, now, pgtype.UUID{}); err != nil {
		slog.Warn("runtime watchdog failed", "error", err)
	}
	return len(rows), moved, nil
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
	if !ok || !runtimeOrderUsable(entries) {
		return false, nil
	}
	move := db.InsertRuntimeMoveParams{
		AgentID: from.AgentID, WorkspaceID: from.WorkspaceID, CreatedAt: pgtype.Timestamptz{Time: now, Valid: true},
		FromRuntimeID: from.RuntimeID, ToRuntimeID: to.RuntimeID, Reason: reason, Applied: from.Enabled,
	}
	if held, err := runtimeFallbackHeld(ctx, s.Queries, from.AgentID); err != nil || held {
		return false, err
	}
	if from.Enabled {
		return true, s.applyRuntimeFallback(ctx, to, move)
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
	return false, s.Queries.InsertRuntimeMove(ctx, move)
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

func runtimeOrderUsable(entries []fallbackEntry) bool {
	return os.Getenv("MULTICA_CONFIG_WRITE_MODE") != "enforce" ||
		(entries[0].ApprovalID.Valid && !slices.ContainsFunc(entries, func(e fallbackEntry) bool { return e.ApprovalID != entries[0].ApprovalID }))
}

func (s *TaskService) fallbackArgs(workspaceID pgtype.UUID, plain, sealed []byte) ([]string, error) {
	raw, err := s.AgentSecrets.Read(agentsecret.FieldAgentCustomArgs, workspaceID, plain, sealed)
	var args []string
	if err == nil && len(raw) > 0 {
		err = json.Unmarshal(raw, &args)
	}
	return args, err
}

// applyRuntimeFallback makes one planned move, rechecking under the locks
// everything the plan assumed.
func (s *TaskService) applyRuntimeFallback(ctx context.Context, to fallbackEntry, move db.InsertRuntimeMoveParams) error {
	enforce := os.Getenv("MULTICA_CONFIG_WRITE_MODE") == "enforce"
	var updated db.Agent
	var requeued []db.AgentTaskQueue
	err := s.runInTx(ctx, func(qtx *db.Queries) error {
		if err := qtx.LockProviderPolicy(ctx, move.ToRuntimeID); err != nil {
			return err
		}
		change, err := PrepareRuntimeSwitch(ctx, qtx, move.WorkspaceID, move.AgentID, move.ToRuntimeID, func(rt db.AgentRuntime) error {
			if rt.Status != "online" || rt.PausedAt.Valid || !fallbackAccessAllowed(to, rt) || (to.ApprovalID.Valid && rt.Provider != to.Provider) {
				return errFallbackStale
			}
			held, err := qtx.RuntimeCacheHeld(ctx, db.RuntimeCacheHeldParams{ID: rt.ID, AtTime: pgtype.Timestamptz{Time: s.now(), Valid: true}})
			if held {
				return errFallbackStale
			}
			return err
		})
		if err != nil {
			return err
		}
		if !change.Moved || change.Agent.RuntimeID != move.FromRuntimeID || change.Agent.OwnerID != to.AgentOwnerID {
			return errFallbackStale
		}
		now := s.now()
		live, err := qtx.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{
			AgentID: move.AgentID, WorkspaceID: move.WorkspaceID, Now: pgtype.Timestamptz{Time: now, Valid: true},
		})
		if err != nil {
			return err
		}
		_, planned, reason, ok := planRuntimeFallback(live, now)
		if !ok || !planned.Enabled || !runtimeOrderUsable(live) || planned.RuntimeID != to.RuntimeID || reason != move.Reason {
			return errFallbackStale
		}
		current, err := qtx.RuntimeFallbackDestinationCurrent(ctx, db.RuntimeFallbackDestinationCurrentParams{
			AgentID: move.AgentID, RuntimeID: to.RuntimeID, UpdatedAt: to.UpdatedAt,
		})
		if err != nil || !current {
			return errors.Join(errFallbackStale, err)
		}
		if enforce {
			if err := s.checkApprovedFallbackEntry(ctx, qtx, to); err != nil {
				return err
			}
		}
		if held, err := runtimeFallbackHeld(ctx, qtx, move.AgentID); err != nil || held {
			return errors.Join(errFallbackStale, err)
		}
		unstarted, err := qtx.ListUnstartedDispatchedTasks(ctx, move.AgentID)
		if IsLockNotAvailable(err) {
			return errFallbackBusy
		}
		if err != nil {
			return fmt.Errorf("list dispatched tasks: %w", err)
		}
		for _, task := range unstarted {
			if task.Leased {
				return errFallbackBusy
			}
		}
		if !enforce {
			if err := qtx.SaveAgentSettingsToFallbackEntry(ctx, move.AgentID); err != nil {
				return fmt.Errorf("save settings of the entry left: %w", err)
			}
		}
		updated, err = qtx.ApplyFallbackEntryToAgent(ctx, db.ApplyFallbackEntryToAgentParams{AgentID: move.AgentID, RuntimeID: move.ToRuntimeID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errFallbackStale
		}
		if err != nil {
			return fmt.Errorf("bind agent: %w", err)
		}
		// The daemon that took these stopped renewing its lease before it
		// started them. A late start is refused, because the claim no longer
		// matches, so they can run on the new runtime.
		for _, task := range unstarted {
			row, err := qtx.RequeueAgentTaskAfterClaimFailure(ctx, db.RequeueAgentTaskAfterClaimFailureParams{
				TaskID: task.ID, RuntimeID: task.RuntimeID, DispatchedAt: task.DispatchedAt,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				continue // started, cancelled or redelivered meanwhile
			}
			if err != nil {
				return fmt.Errorf("requeue undelivered task: %w", err)
			}
			requeued = append(requeued, row)
		}
		return qtx.InsertRuntimeMove(ctx, move)
	})
	if err != nil {
		return err
	}
	slog.Info("runtime fallback: moved agent", append(runtimeMoveAttrs(move), "requeued", len(requeued))...)
	for _, task := range requeued {
		s.forgetTaskReclaim(task)
		s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, task)
	}
	s.publishAgentStatus(updated)
	s.NotifyRuntimeMayHaveWork(move.ToRuntimeID)
	return nil
}

func runtimeMoveAttrs(m db.InsertRuntimeMoveParams) []any {
	return []any{
		"agent_id", util.UUIDToString(m.AgentID), "from_runtime_id", util.UUIDToString(m.FromRuntimeID),
		"to_runtime_id", util.UUIDToString(m.ToRuntimeID), "reason", m.Reason,
	}
}

// SaveRuntimeOrder replaces an agent's ordered runtime list and gives the agent
// the settings of the entry it is on. It takes the locks of a runtime switch,
// so a sweep cannot move the agent in between; ErrSwitchFenced means one did
// before. entries are already validated and authorized; keep lists their
// runtimes. With keepCurrent the agent's own settings win over those of the
// entry it is on, also when they changed after entries were built.
func (s *TaskService) SaveRuntimeOrder(ctx context.Context, agent db.Agent, entries []db.UpsertRuntimeOrderEntryParams, keep []pgtype.UUID, keepCurrent bool, readArgs func(context.Context, *db.Queries, db.Agent, pgtype.UUID) ([]string, error)) (db.Agent, error) {
	updated := agent
	err := s.runInTx(ctx, func(qtx *db.Queries) error {
		change, err := PrepareRuntimeSwitch(ctx, qtx, agent.WorkspaceID, agent.ID, agent.RuntimeID, func(db.AgentRuntime) error { return nil })
		if err != nil {
			return err
		}
		if change.Moved {
			return ErrSwitchFenced
		}
		if err := qtx.UnlistRuntimeOrderEntriesExcept(ctx, db.UnlistRuntimeOrderEntriesExceptParams{AgentID: agent.ID, Keep: keep}); err != nil {
			return fmt.Errorf("remove entries: %w", err)
		}
		for _, entry := range entries {
			if !keepCurrent || entry.RuntimeID != change.Agent.RuntimeID {
				if err := s.auditRuntimeOrderArgs(ctx, qtx, change.Agent, entry, readArgs); err != nil {
					return fmt.Errorf("audit entry arguments: %w", err)
				}
			}
			if err := qtx.UpsertRuntimeOrderEntry(ctx, entry); err != nil {
				return fmt.Errorf("save entry: %w", err)
			}
		}
		if keepCurrent {
			if err := qtx.SaveAgentSettingsToFallbackEntry(ctx, agent.ID); err != nil {
				return fmt.Errorf("keep the agent's settings: %w", err)
			}
		}
		if len(entries) > 0 {
			if updated, err = qtx.ApplyFallbackEntryToAgent(ctx, db.ApplyFallbackEntryToAgentParams{AgentID: agent.ID, RuntimeID: agent.RuntimeID}); err != nil {
				return fmt.Errorf("apply the current entry: %w", err)
			}
		}
		return recordRuntimeOrderSaved(ctx, qtx, agent)
	})
	if err != nil {
		return db.Agent{}, err
	}
	s.publishAgentStatus(updated)
	return updated, nil
}

// ApplyApprovedRuntimeOrder changes only positions and authorizer in a saved
// order. The caller holds the agent and selected runtime locks and commits
// the matching approval receipt in this transaction.
func ApplyApprovedRuntimeOrder(ctx context.Context, q *db.Queries, agent db.Agent, order []pgtype.UUID, approvalID, ownerID pgtype.UUID) error {
	if err := q.UnlistRuntimeOrderEntriesExcept(ctx, db.UnlistRuntimeOrderEntriesExceptParams{AgentID: agent.ID, Keep: order}); err != nil {
		return err
	}
	if err := q.SaveAgentSettingsToFallbackEntry(ctx, agent.ID); err != nil {
		return err
	}
	n, err := q.SetApprovedRuntimeOrder(ctx, db.SetApprovedRuntimeOrderParams{AgentID: agent.ID, RuntimeIds: order, ApprovalID: approvalID, ApprovedBy: ownerID})
	if err != nil || n != int64(len(order)) {
		return errors.Join(errFallbackStale, err)
	}
	rows, err := q.ListRuntimeOrderSettings(ctx, agent.ID)
	if err != nil || len(rows) != len(order) {
		return errors.Join(errFallbackStale, err)
	}
	for i, row := range rows {
		if row.RuntimeID != order[i] || row.AuthorizedBy != ownerID || row.ApprovalID != approvalID {
			return errFallbackStale
		}
	}
	return recordRuntimeOrderSaved(ctx, q, agent)
}

func recordRuntimeOrderSaved(ctx context.Context, q *db.Queries, agent db.Agent) error {
	return q.InsertRuntimeMove(ctx, db.InsertRuntimeMoveParams{AgentID: agent.ID, WorkspaceID: agent.WorkspaceID,
		CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, ToRuntimeID: agent.RuntimeID, Reason: RuntimeMoveOrderSaved, Applied: true})
}

// BackupRuntime returns where an agent's work goes when the leaving runtimes
// stop taking any: the usable runtime it already moved to, or the one the next
// sweep picks. It is not valid when the work would stay.
func (s *TaskService) BackupRuntime(ctx context.Context, agent db.Agent, leaving []pgtype.UUID) (pgtype.UUID, error) {
	return s.backupRuntime(ctx, s.Queries, agent, leaving)
}

func (s *TaskService) backupRuntime(ctx context.Context, q *db.Queries, agent db.Agent, leaving []pgtype.UUID) (pgtype.UUID, error) {
	if !slices.Contains(leaving, agent.RuntimeID) {
		rt, err := q.GetAgentRuntime(ctx, agent.RuntimeID)
		// The agent may have no runtime left, which is as unusable as an offline one.
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return pgtype.UUID{}, err
		}
		if err == nil && rt.Status == "online" && !rt.PausedAt.Valid {
			return agent.RuntimeID, nil
		}
	}
	entries, err := q.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{
		AgentID: agent.ID, WorkspaceID: agent.WorkspaceID, Now: pgtype.Timestamptz{Time: s.now(), Valid: true}})
	if err != nil || len(entries) == 0 || !entries[0].Enabled || !runtimeOrderUsable(entries) {
		return pgtype.UUID{}, err
	}
	if held, err := runtimeFallbackHeld(ctx, q, agent.ID); err != nil || held {
		return pgtype.UUID{}, err
	}
	for i := range entries {
		entries[i].Paused = entries[i].Paused || slices.Contains(leaving, entries[i].RuntimeID)
	}
	if _, to, _, ok := planRuntimeFallback(entries, time.Now()); ok {
		return to.RuntimeID, nil
	}
	return pgtype.UUID{}, nil
}

// ReviewRuntimeEntries validates the agent's approved order before it can be
// used for a per-task review route.
func (s *TaskService) ReviewRuntimeEntries(ctx context.Context, q *db.Queries, workspace, agent pgtype.UUID) ([]fallbackEntry, error) {
	entries, err := q.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{
		WorkspaceID: workspace, AgentID: agent, Now: pgtype.Timestamptz{Time: s.now(), Valid: true},
	})
	if err != nil || len(entries) == 0 || !entries[0].Enabled || !runtimeOrderUsable(entries) {
		return nil, err
	}
	if held, err := runtimeFallbackHeld(ctx, q, agent); err != nil || held {
		return nil, err
	}
	if os.Getenv("MULTICA_CONFIG_WRITE_MODE") == "enforce" {
		if err := s.checkApprovedFallbackEntry(ctx, q, entries[0]); err != nil {
			if errors.Is(err, errFallbackStale) || errors.Is(err, pgx.ErrNoRows) {
				return nil, nil
			}
			return nil, err
		}
	}
	return entries, nil
}

func (s *TaskService) checkApprovedFallbackEntry(ctx context.Context, q *db.Queries, entry fallbackEntry) error {
	settings, err := q.ApprovedRuntimeOrderCurrent(ctx, db.ApprovedRuntimeOrderCurrentParams{AgentID: entry.AgentID, ApprovalID: entry.ApprovalID})
	if err != nil {
		return errors.Join(errFallbackStale, err)
	}
	authorizer, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{WorkspaceID: entry.WorkspaceID, UserID: entry.AuthorizedBy})
	if err != nil || !capability.Can(authorizer.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true}) {
		return errors.Join(errFallbackStale, err)
	}
	active, activeErr := s.fallbackArgs(entry.WorkspaceID, settings.AgentArgs, settings.AgentArgsSealed)
	approved, approvedErr := s.fallbackArgs(entry.WorkspaceID, settings.EntryArgs, settings.EntryArgsSealed)
	if activeErr != nil || approvedErr != nil || !slices.Equal(active, approved) {
		return errFallbackStale
	}
	return nil
}
