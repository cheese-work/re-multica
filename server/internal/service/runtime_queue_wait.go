package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"golang.org/x/mod/semver"
)

// RuntimeQueueReport is the claim-pause portion of a live daemon report.
type RuntimeQueueReport struct {
	Reported bool
	Reason   protocol.ClaimPause
	Since    *time.Time
}

// RuntimeQueueWait is shared by the runtime API and the inbox incident snapshot.
type RuntimeQueueWait struct {
	Machine   string     `json:"machine"`
	Version   string     `json:"version,omitempty"`
	Reason    string     `json:"reason"`
	Since     *time.Time `json:"since,omitempty"`
	LastClaim *time.Time `json:"last_claim,omitempty"`
	Waiting   int64      `json:"waiting"`
	Oldest    *time.Time `json:"-"`
	OverFive  int64      `json:"-"`
}

func runtimeQueueMachineKey(rt db.AgentRuntime) string {
	prefix := util.UUIDToString(rt.WorkspaceID) + "/"
	if rt.OwnerID.Valid && rt.RuntimeMode == "local" {
		var meta struct {
			HostID string `json:"host_id"`
		}
		_ = json.Unmarshal(rt.Metadata, &meta)
		if host := strings.TrimSpace(meta.HostID); host != "" {
			return prefix + util.UUIDToString(rt.OwnerID) + "/host/" + host
		}
	}
	if rt.OwnerID.Valid && rt.DaemonID.String != "" {
		return prefix + util.UUIDToString(rt.OwnerID) + "/" + rt.DaemonID.String
	}
	return prefix + util.UUIDToString(rt.ID)
}

func RuntimeQueueWaits(ctx context.Context, q *db.Queries, runtimes []db.AgentRuntime, read func(db.AgentRuntime) RuntimeQueueReport) (map[pgtype.UUID]*RuntimeQueueWait, error) {
	ids := make([]pgtype.UUID, 0, len(runtimes))
	keys := make(map[pgtype.UUID]string, len(runtimes))
	groups := make(map[string][]db.AgentRuntime)
	for _, rt := range runtimes {
		key := runtimeQueueMachineKey(rt)
		ids = append(ids, rt.ID)
		keys[rt.ID] = key
		groups[key] = append(groups[key], rt)
	}
	facts, err := q.ListRuntimeQueueFacts(ctx, ids)
	if err != nil {
		return nil, err
	}
	waits := make(map[string]*RuntimeQueueWait, len(groups))
	for _, row := range facts {
		key := keys[row.RuntimeID]
		wait := waits[key]
		if wait == nil {
			wait = &RuntimeQueueWait{}
			waits[key] = wait
		}
		wait.Waiting += row.Total
		wait.OverFive += row.OverFive
		if row.Oldest.Valid && (wait.Oldest == nil || row.Oldest.Time.Before(*wait.Oldest)) {
			wait.Oldest = &row.Oldest.Time
		}
		if row.LastClaim.Valid && (wait.LastClaim == nil || row.LastClaim.Time.After(*wait.LastClaim)) {
			wait.LastClaim = &row.LastClaim.Time
		}
	}
	out := make(map[pgtype.UUID]*RuntimeQueueWait)
	for key, wait := range waits {
		if wait.Waiting == 0 {
			continue
		}
		group := groups[key]
		wait.setClaimStatus(group, read)
		for _, rt := range group {
			out[rt.ID] = wait
		}
	}
	return out, nil
}

func (w *RuntimeQueueWait) setClaimStatus(runtimes []db.AgentRuntime, read func(db.AgentRuntime) RuntimeQueueReport) {
	rt := runtimes[0]
	w.Machine = strings.TrimSpace(rt.CustomName.String)
	if w.Machine == "" {
		w.Machine = rt.Name
		if _, hostname, ok := strings.Cut(rt.Name, " ("); ok {
			w.Machine = strings.TrimSuffix(hostname, ")")
		}
	}
	var meta struct {
		Version string `json:"cli_version"`
	}
	_ = json.Unmarshal(rt.Metadata, &meta)
	w.Version = meta.Version
	w.Reason = "unknown"
	allOffline, allPaused, reported := true, true, false
	daemons := make(map[string]bool)
	var common RuntimeQueueReport
	samePause := true
	var offlineSince, pausedSince *time.Time
	for _, rt := range runtimes {
		allOffline = allOffline && rt.Status == "offline"
		allPaused = allPaused && rt.PausedAt.Valid
		if rt.LastSeenAt.Valid && (offlineSince == nil || rt.LastSeenAt.Time.After(*offlineSince)) {
			offlineSince = &rt.LastSeenAt.Time
		}
		if rt.PausedAt.Valid && (pausedSince == nil || rt.PausedAt.Time.After(*pausedSince)) {
			pausedSince = &rt.PausedAt.Time
		}
		if read == nil || rt.Status != "online" {
			continue
		}
		daemon := rt.DaemonID.String
		if daemon == "" {
			daemon = util.UUIDToString(rt.ID)
		}
		if daemons[daemon] {
			continue
		}
		report := read(rt)
		reported = reported || report.Reported || report.Reason != ""
		if len(daemons) == 0 {
			common = report
		} else if report.Reason != common.Reason {
			samePause = false
		} else if report.Since != nil && (common.Since == nil || report.Since.After(*common.Since)) {
			common.Since = report.Since
		}
		daemons[daemon] = true
	}
	version := "v" + strings.TrimPrefix(w.Version, "v")
	switch {
	case allOffline:
		w.Reason, w.Since = "offline", offlineSince
	case allPaused:
		w.Reason, w.Since = "paused", pausedSince
	case samePause && (common.Reason == protocol.LowDisk || common.Reason == protocol.LowMemory || common.Reason == protocol.UpdateHold):
		w.Reason, w.Since = string(common.Reason), common.Since
	case !reported && rt.RuntimeMode == "local" && semver.IsValid(version) && semver.Compare(version, "v0.17.4") <= 0:
		w.Reason = "old_daemon"
	}
}
