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
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// ObserveRuntimeCapacity returns queued spills when their peers become unusable.
// It then samples queued waits and offers at most one run per enabled workspace
// to its ordered backup.
func (s *TaskService) ObserveRuntimeCapacity(ctx context.Context, readSlots func(context.Context, db.AgentRuntime) RuntimeSlotReport) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	returned, err := s.Queries.ReturnUnavailableCapacitySpills(ctx)
	if err != nil {
		return fmt.Errorf("return unavailable capacity spills: %w", err)
	}
	for _, task := range returned {
		s.notifyTaskAvailable(task)
	}
	workspaces, err := s.Queries.ListRuntimeCapacityObservationWorkspaces(ctx)
	if err != nil {
		return err
	}
	for _, workspace := range workspaces {
		if err := s.observeWorkspaceCapacity(ctx, workspace, readSlots); err != nil {
			return fmt.Errorf("workspace %s: %w", util.UUIDToString(workspace.ID), err)
		}
	}
	return nil
}

type RuntimeSlotReport struct {
	Checkouts     *protocol.CheckoutReports
	Reason        protocol.ClaimPause
	PausedSeconds int64
	Active        int64
	Max           int
}

func (r RuntimeSlotReport) spillable() bool {
	switch r.Reason {
	case "":
		return r.Active >= int64(r.Max)
	case protocol.LowDisk, protocol.LowMemory:
		return r.PausedSeconds >= 180
	default:
		return false
	}
}

func (r RuntimeSlotReport) known() bool {
	return r.Max > 0 && r.Max <= protocol.MaxDaemonConcurrentTasks && r.Active >= 0
}

// ShouldSpill reports whether a known machine is full or persistently paused.
func (r RuntimeSlotReport) ShouldSpill() bool {
	return r.known() && r.spillable()
}

// CanClaim reports whether a known machine is accepting work and has a free slot.
func (r RuntimeSlotReport) CanClaim() bool {
	return r.known() && r.Reason == "" && !r.spillable()
}

func (s *TaskService) observeWorkspaceCapacity(ctx context.Context, workspace db.ListRuntimeCapacityObservationWorkspacesRow, readSlots func(context.Context, db.AgentRuntime) RuntimeSlotReport) error {
	runtimes, err := s.Queries.ListAgentRuntimes(ctx, workspace.ID)
	if err != nil {
		return err
	}
	type machine struct {
		daemon string
		owner  pgtype.UUID
	}
	reports := make(map[machine]RuntimeSlotReport)
	slots := func(rt db.AgentRuntime) RuntimeSlotReport {
		key := machine{daemon: rt.DaemonID.String, owner: rt.OwnerID}
		if key.daemon == "" || !key.owner.Valid {
			return RuntimeSlotReport{}
		}
		report, found := reports[key]
		if !found {
			report = readSlots(ctx, rt)
			reports[key] = report
		}
		return report
	}
	byID := make(map[pgtype.UUID]db.AgentRuntime, len(runtimes))
	for _, rt := range runtimes {
		byID[rt.ID] = rt
	}
	now := s.now()
	var known, unknown, full, waits, eligible int
	var entries map[pgtype.UUID][]fallbackEntry
	var candidate *capacitySpill
	for _, rt := range runtimes {
		if rt.Status != "online" {
			continue
		}
		report := slots(rt)
		if !report.known() {
			unknown++
			continue
		}
		known++
		if !report.spillable() {
			continue
		}
		full++
		rows, err := s.Queries.ListRuntimeCapacityWaits(ctx, db.ListRuntimeCapacityWaitsParams{RuntimeID: rt.ID, WorkspaceID: workspace.ID})
		if err != nil {
			return err
		}
		if len(rows) > 0 && entries == nil {
			ordered, err := s.Queries.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{
				WorkspaceID: workspace.ID, Now: pgtype.Timestamptz{Time: now, Valid: true},
			})
			if err != nil {
				return err
			}
			entries = make(map[pgtype.UUID][]fallbackEntry)
			for _, entry := range ordered {
				entries[entry.AgentID] = append(entries[entry.AgentID], entry)
			}
		}
		for _, row := range rows {
			if workspace.Spill {
				allowCheckout(ctx, s.Queries, &row, rt.ID, report, &db.MoveCapacitySpillTaskParams{})
				if row.Blocker == "session_or_workdir" && report.Reason != "" {
					if err := s.Queries.NoteUnverifiedCheckout(ctx, db.NoteUnverifiedCheckoutParams{TaskID: row.ID, RuntimeID: rt.ID}); err != nil {
						return err
					}
				}
			}
			target, reason, err := capacityWaitDecision(ctx, s.Queries, row, rt, entries[row.AgentID], byID, slots)
			if err != nil {
				return err
			}
			waits++
			if reason == "eligible" {
				eligible++
				if candidate == nil && workspace.Spill {
					candidate = &capacitySpill{row.ID, row.AgentID, rt.ID, target}
				}
			}
			if !workspace.Observe {
				continue
			}
			slog.Info("runtime capacity: queued wait",
				"workspace_id", util.UUIDToString(workspace.ID), "task_id", util.UUIDToString(row.ID),
				"source_runtime_id", util.UUIDToString(rt.ID), "provider", rt.Provider,
				"target_runtime_id", util.UUIDToString(target), "reason", reason,
				"queued_at", row.QueuedAt.Time)
		}
	}
	if workspace.Observe {
		slog.Info("runtime capacity: observation complete", "workspace_id", util.UUIDToString(workspace.ID),
			"known_runtime_slots", known, "unknown_runtime_slots", unknown, "full_runtimes", full,
			"queued_waits", waits, "eligible_waits", eligible)
	}
	if candidate != nil {
		return s.spillQueuedRun(ctx, workspace.ID, *candidate, readSlots)
	}
	return nil
}

type capacitySpill struct {
	task, agent, source, target pgtype.UUID
}

func (s *TaskService) spillQueuedRun(ctx context.Context, workspace pgtype.UUID, move capacitySpill,
	readSlots func(context.Context, db.AgentRuntime) RuntimeSlotReport,
) error {
	if s.TxStarter == nil {
		return errors.New("runtime capacity spill requires a transaction")
	}
	var moved db.AgentTaskQueue
	err := s.runInTx(ctx, func(q *db.Queries) error {
		// The workspace row serializes passes and fences the feature switch.
		// Runtime locks permit enqueue's KEY SHARE. Take them before the agent,
		// as claim delivery does, and use NOWAIT for the task (failure locks it first).
		if _, err := q.LockWorkspaceForCapacitySpill(ctx, workspace); err != nil {
			return err
		}
		locked, err := q.LockCapacitySpillRuntimes(ctx, db.LockCapacitySpillRuntimesParams{
			WorkspaceID: workspace, RuntimeIds: []pgtype.UUID{move.source, move.target},
		})
		if err != nil || len(locked) != 2 {
			return err
		}
		if _, err := q.GetAgentForUpdate(ctx, move.agent); err != nil {
			return err
		}
		if _, err := q.LockCapacitySpillTask(ctx, move.task); err != nil {
			return err
		}
		rows, err := q.ListRuntimeCapacityWaits(ctx, db.ListRuntimeCapacityWaitsParams{
			RuntimeID: move.source, WorkspaceID: workspace, TaskID: move.task,
		})
		if err != nil || len(rows) == 0 || rows[0].AgentID != move.agent {
			return err
		}
		ordered, err := q.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{
			WorkspaceID: workspace, AgentID: move.agent, Now: pgtype.Timestamptz{Time: s.now(), Valid: true},
		})
		if err != nil {
			return err
		}
		runtimes := map[pgtype.UUID]db.AgentRuntime{locked[0].ID: locked[0], locked[1].ID: locked[1]}
		source, peer := runtimes[move.source], runtimes[move.target]
		if err := q.LockRuntimeClaimCapacity(ctx, move.target); err != nil {
			return err
		}
		load, err := q.CapacitySpillMachineLoad(ctx, db.CapacitySpillMachineLoadParams{
			WorkspaceID: workspace, OwnerID: peer.OwnerID, DaemonID: peer.DaemonID,
		})
		if err != nil {
			return err
		}
		sourceReport := readSlots(ctx, source)
		report := readSlots(ctx, peer)
		if !sourceReport.ShouldSpill() || !report.known() {
			return nil
		}
		report.Active = max(report.Active, load.Active) + load.Reserved
		params := db.MoveCapacitySpillTaskParams{SpillReason: string(sourceReport.Reason), TaskID: move.task, SourceRuntimeID: move.source, TargetRuntimeID: move.target}
		allowCheckout(ctx, q, &rows[0], source.ID, sourceReport, &params)
		target, reason, err := capacityWaitDecision(ctx, q, rows[0], source, ordered, runtimes, func(db.AgentRuntime) RuntimeSlotReport {
			return report
		})
		if err != nil || reason != "eligible" || target != move.target {
			return err
		}
		moved, err = q.MoveCapacitySpillTask(ctx, params)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) || IsLockNotAvailable(err) {
		return nil
	}
	if err == nil && moved.ID.Valid {
		s.notifyTaskAvailable(moved)
	}
	return err
}

func capacityWaitDecision(ctx context.Context, q *db.Queries, row db.ListRuntimeCapacityWaitsRow, source db.AgentRuntime,
	entries []fallbackEntry, runtimes map[pgtype.UUID]db.AgentRuntime, slots func(db.AgentRuntime) RuntimeSlotReport,
) (pgtype.UUID, string, error) {
	noTarget := pgtype.UUID{}
	if row.Blocker != "" {
		return noTarget, row.Blocker, nil
	}
	held, err := runtimeFallbackHeld(ctx, q, row.AgentID)
	if err != nil {
		return noTarget, "", err
	}
	if held {
		return noTarget, "manual_hold", nil
	}
	for i, from := range entries {
		if from.RuntimeID != source.ID {
			continue
		}
		if !capacityProviderUsable(from, row.ProviderAdmitted) {
			return noTarget, "source_unusable", nil
		}
		reason := "no_later_same_provider_peer"
		for _, entry := range entries[i+1:] {
			peer := runtimes[entry.RuntimeID]
			if entry.Provider != source.Provider || peer.DaemonID.String == source.DaemonID.String {
				continue
			}
			switch {
			case !peer.OwnerID.Valid || !capacityProviderUsable(entry, row.ProviderAdmitted):
				reason = "peer_unusable"
			case peer.RuntimeMode != source.RuntimeMode || len(entry.ExclusiveTags) != 0:
				reason = "peer_restricted"
			default:
				report := slots(peer)
				switch {
				case !report.known():
					reason = "peer_capacity_unknown"
				case report.Reason != "":
					reason = "peer_paused"
				case report.Active >= int64(report.Max):
					reason = "peer_full"
				default:
					reason = ""
				}
			}
			if reason != "" {
				continue
			}
			if peer.MaxConcurrentTasks.Valid {
				active, err := q.CountActiveTasksByRuntime(ctx, peer.ID)
				if err != nil {
					return noTarget, "", err
				}
				if active >= int64(peer.MaxConcurrentTasks.Int32) {
					reason = "peer_runtime_full"
					continue
				}
			}
			for _, check := range []func(context.Context, pgtype.UUID) (bool, error){
				q.TaskHeldByProcessCleanupCheck, q.TaskBlockedByProcessCleanup,
			} {
				blocked, err := check(ctx, row.ID)
				if err != nil {
					return noTarget, "", err
				}
				if blocked {
					return noTarget, "process_cleanup", nil
				}
			}
			return peer.ID, "eligible", nil
		}
		return noTarget, reason, nil
	}
	return noTarget, "source_not_in_order", nil
}

// The peer shares the source's workspace and provider policy.
func capacityProviderUsable(entry fallbackEntry, admitted bool) bool {
	blocked := RuntimeFallbackBlocked(entry)
	return blocked == "" || (blocked == "provider_saver" && admitted)
}
