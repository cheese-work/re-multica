package handler

import (
	"context"
	"encoding/json"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func validSandboxReport(report *protocol.SandboxReport, now time.Time) bool {
	return report != nil && (report.State == "off" || ((report.State == "on" || report.State == "unknown") && !report.HostMaintenance)) &&
		report.ObservedAtMS >= now.Add(-3*time.Minute).UnixMilli() &&
		report.ObservedAtMS <= now.Add(15*time.Second).UnixMilli()
}

// Merge just the report into the authorized runtime. An older transport can
// arrive after a newer one, so only accept a newer observation. Coalesce
// unchanged observations to keep routine heartbeats from rewriting the row.
func (h *Handler) saveSandboxReport(ctx context.Context, runtimeID string, report *protocol.SandboxReport) error {
	if !validSandboxReport(report, time.Now()) {
		return nil
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = h.DB.Exec(ctx, `
		UPDATE agent_runtime
		SET metadata = metadata || jsonb_build_object('sandbox', $2::jsonb)
		WHERE id = $1 AND (
			metadata->'sandbox' IS NULL OR
			(metadata->'sandbox'->'observed_at_ms' < ($2::jsonb)->'observed_at_ms' AND (
				((metadata->'sandbox') - 'observed_at_ms') IS DISTINCT FROM ($2::jsonb - 'observed_at_ms')
				OR metadata->'sandbox'->'observed_at_ms' < to_jsonb($3::bigint)
			))
		)`, parseUUID(runtimeID), raw, report.ObservedAtMS-30_000)
	return err
}
