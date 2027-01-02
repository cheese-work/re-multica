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

// RuntimeQueueReport contains the live daemon information relevant to queue waits.
type RuntimeQueueReport struct {
	Reported bool
	Reason   protocol.ClaimPause
	Since    *time.Time
	Active   int64
	Max      int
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
	byID := make(map[pgtype.UUID]db.AgentRuntime, len(runtimes))
	for _, rt := range runtimes {
		key := runtimeQueueMachineKey(rt)
		ids = append(ids, rt.ID)
		keys[rt.ID] = key
		byID[rt.ID] = rt
	}
	facts, err := q.ListRuntimeQueueFacts(ctx, ids)
	if err != nil {
		return nil, err
	}
	waits := make(map[string]*RuntimeQueueWait)
	for _, row := range facts {
		key := keys[row.RuntimeID]
		wait := waits[key]
		if wait == nil {
			wait = &RuntimeQueueWait{Machine: runtimeQueueMachineLabel(byID[row.RuntimeID])}
			waits[key] = wait
		}
		wait.Waiting += row.Total
		if row.Oldest.Valid && (wait.Oldest == nil || row.Oldest.Time.Before(*wait.Oldest)) {
			wait.Oldest = &row.Oldest.Time
		}
		if row.LastClaim.Valid && (wait.LastClaim == nil || row.LastClaim.Time.After(*wait.LastClaim)) {
			wait.LastClaim = &row.LastClaim.Time
		}
	}
	out := make(map[pgtype.UUID]*RuntimeQueueWait)
	reports := make(map[string]RuntimeQueueReport)
	for _, row := range facts {
		if row.Total == 0 {
			continue
		}
		rt := byID[row.RuntimeID]
		wait := *waits[keys[row.RuntimeID]]
		if read != nil && rt.Status == "online" && !rt.PausedAt.Valid {
			key := util.UUIDToString(rt.OwnerID) + "/" + rt.DaemonID.String
			if rt.DaemonID.String == "" {
				key = util.UUIDToString(rt.ID)
			}
			if _, ok := reports[key]; !ok {
				reports[key] = read(rt)
			}
			wait.setClaimStatus(rt, reports[key], row.KnownReason)
		} else {
			wait.setClaimStatus(rt, RuntimeQueueReport{}, row.KnownReason)
		}
		if wait.Reason == "unknown" || wait.Reason == "old_daemon" {
			wait.OverFive = row.UnexplainedOverFive
			if row.Mixed || wait.OverFive == 0 {
				// A single reason cannot describe a queue whose runs have different constraints.
				wait.Reason = ""
			}
		}
		out[rt.ID] = &wait
	}
	return out, nil
}

func runtimeQueueMachineLabel(rt db.AgentRuntime) string {
	if name := strings.TrimSpace(rt.CustomName.String); name != "" {
		return name
	}
	if _, hostname, ok := strings.Cut(rt.Name, " ("); ok {
		return strings.TrimSuffix(hostname, ")")
	}
	return rt.Name
}

func (w *RuntimeQueueWait) setClaimStatus(rt db.AgentRuntime, report RuntimeQueueReport, known string) {
	var meta struct {
		Version string `json:"cli_version"`
	}
	_ = json.Unmarshal(rt.Metadata, &meta)
	w.Version = meta.Version
	version := "v" + strings.TrimPrefix(w.Version, "v")
	switch {
	case rt.Status == "offline":
		w.Reason = "offline"
		if rt.LastSeenAt.Valid {
			w.Since = &rt.LastSeenAt.Time
		}
	case rt.PausedAt.Valid:
		w.Reason, w.Since = "paused", &rt.PausedAt.Time
	case report.Reason == protocol.LowDisk || report.Reason == protocol.LowMemory || report.Reason == protocol.UpdateHold:
		w.Reason, w.Since = string(report.Reason), report.Since
	case known == "quota":
		w.Reason = known
	case report.Max > 0 && report.Active >= int64(report.Max):
		w.Reason = "busy"
	case known != "":
		w.Reason = known
	case !report.Reported && rt.RuntimeMode == "local" && semver.IsValid(version) && semver.Compare(version, "v0.18.0-20261229-1553") <= 0:
		w.Reason = "old_daemon"
	default:
		w.Reason = "unknown"
	}
}
