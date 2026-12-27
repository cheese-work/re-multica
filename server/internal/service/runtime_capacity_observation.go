package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// ObserveRuntimeCapacity samples queued waits in opted-in workspaces. These are
// point-in-time decisions. Only the normal claim path can dispatch a task.
func (s *TaskService) ObserveRuntimeCapacity(ctx context.Context, readSlots func(context.Context, db.AgentRuntime) (int64, int)) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	workspaces, err := s.Queries.ListRuntimeCapacityObservationWorkspaces(ctx)
	if err != nil {
		return err
	}
	for _, workspace := range workspaces {
		if err := s.observeWorkspaceCapacity(ctx, workspace, readSlots); err != nil {
			return fmt.Errorf("workspace %s: %w", util.UUIDToString(workspace), err)
		}
	}
	return nil
}

type runtimeSlotReport struct {
	active int64
	max    int
}

func (r runtimeSlotReport) known() bool {
	return r.max > 0 && r.active >= 0
}

func (s *TaskService) observeWorkspaceCapacity(ctx context.Context, workspace pgtype.UUID, readSlots func(context.Context, db.AgentRuntime) (int64, int)) error {
	runtimes, err := s.Queries.ListAgentRuntimes(ctx, workspace)
	if err != nil {
		return err
	}
	type machine struct {
		daemon string
		owner  pgtype.UUID
	}
	reports := make(map[machine]runtimeSlotReport)
	slots := func(rt db.AgentRuntime) runtimeSlotReport {
		key := machine{daemon: rt.DaemonID.String, owner: rt.OwnerID}
		if key.daemon == "" || !key.owner.Valid {
			return runtimeSlotReport{}
		}
		report, found := reports[key]
		if !found {
			report.active, report.max = readSlots(ctx, rt)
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
		if report.active < int64(report.max) {
			continue
		}
		full++
		rows, err := s.Queries.ListRuntimeCapacityWaits(ctx, db.ListRuntimeCapacityWaitsParams{RuntimeID: rt.ID, WorkspaceID: workspace})
		if err != nil {
			return err
		}
		if len(rows) > 0 && entries == nil {
			ordered, err := s.Queries.ListRuntimeFallbackEntries(ctx, db.ListRuntimeFallbackEntriesParams{
				WorkspaceID: workspace, Now: pgtype.Timestamptz{Time: now, Valid: true},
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
			target, reason, err := s.capacityWaitDecision(ctx, row, rt, entries[row.AgentID], byID, slots)
			if err != nil {
				return err
			}
			waits++
			if target.Valid {
				eligible++
			}
			slog.Info("runtime capacity: queued wait",
				"workspace_id", util.UUIDToString(workspace), "task_id", util.UUIDToString(row.ID),
				"source_runtime_id", util.UUIDToString(rt.ID), "provider", rt.Provider,
				"target_runtime_id", util.UUIDToString(target), "reason", reason,
				"queued_at", row.QueuedAt.Time)
		}
	}
	slog.Info("runtime capacity: observation complete", "workspace_id", util.UUIDToString(workspace),
		"known_runtime_slots", known, "unknown_runtime_slots", unknown, "full_runtimes", full,
		"queued_waits", waits, "eligible_waits", eligible)
	return nil
}

func (s *TaskService) capacityWaitDecision(ctx context.Context, row db.ListRuntimeCapacityWaitsRow, source db.AgentRuntime,
	entries []fallbackEntry, runtimes map[pgtype.UUID]db.AgentRuntime, slots func(db.AgentRuntime) runtimeSlotReport,
) (pgtype.UUID, string, error) {
	noTarget := pgtype.UUID{}
	if row.Blocker != "" {
		return noTarget, row.Blocker, nil
	}
	held, err := runtimeFallbackHeld(ctx, s.Queries, row.AgentID)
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
		if RuntimeFallbackBlocked(from) != "" {
			return noTarget, "source_unusable", nil
		}
		reason := "no_later_same_provider_peer"
		for _, entry := range entries[i+1:] {
			peer := runtimes[entry.RuntimeID]
			if entry.Provider != source.Provider || peer.DaemonID.String == source.DaemonID.String {
				continue
			}
			switch {
			case !peer.OwnerID.Valid || RuntimeFallbackBlocked(entry) != "":
				reason = "peer_unusable"
			case peer.RuntimeMode != source.RuntimeMode || len(entry.ExclusiveTags) != 0:
				reason = "peer_restricted"
			default:
				report := slots(peer)
				switch {
				case !report.known():
					reason = "peer_capacity_unknown"
				case report.active >= int64(report.max):
					reason = "peer_full"
				default:
					reason = ""
				}
			}
			if reason != "" {
				continue
			}
			if peer.MaxConcurrentTasks.Valid {
				active, err := s.Queries.CountActiveTasksByRuntime(ctx, peer.ID)
				if err != nil {
					return noTarget, "", err
				}
				if active >= int64(peer.MaxConcurrentTasks.Int32) {
					reason = "peer_runtime_full"
					continue
				}
			}
			for _, check := range []func(context.Context, pgtype.UUID) (bool, error){
				s.Queries.TaskHeldByProcessCleanupCheck, s.Queries.TaskBlockedByProcessCleanup,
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
