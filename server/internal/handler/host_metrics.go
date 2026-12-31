package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func (h *Handler) storeHostMetrics(ctx context.Context, runtimeIDs []string, sample protocol.Resources) {
	values := protocol.Resources{}
	// Keep the product surface independent of the operational metrics registry.
	for _, key := range []string{protocol.HostCPUPercent, "host_memory_total_bytes", "host_memory_available_bytes",
		"host_disk_total_bytes", "host_disk_free_bytes", protocol.HostGPUPercent, protocol.HostGPUTotal,
		protocol.HostGPUUsed, protocol.HostGPUTemperature} {
		if value, ok := sample[key]; ok && value >= 0 && !math.IsInf(value, 0) {
			values[key] = value
		}
	}
	if len(values) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	_, err := h.DB.Exec(ctx, `INSERT INTO runtime_host_sample (workspace_id, machine, coarse, bucket, sampled_at, gauges)
		SELECT DISTINCT rt.workspace_id,
			CASE WHEN rt.metadata->>'host_id' ~ '^[0-9a-f]{64}$' THEN 'host:' || (rt.metadata->>'host_id')
				ELSE 'local:' || rt.daemon_id END,
			tier.coarse, date_bin(tier.width, statement_timestamp(), '2000-01-01 UTC'),
			statement_timestamp(), $2::jsonb
		FROM agent_runtime rt
		CROSS JOIN (VALUES (false, interval '1 minute'), (true, interval '10 minutes')) tier(coarse, width)
		WHERE rt.id IN (SELECT unnest($1::text[])::uuid) AND rt.runtime_mode = 'local'
			AND rt.daemon_id ~ '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$'
		ON CONFLICT (workspace_id, machine, coarse, bucket) DO UPDATE
			SET sampled_at = EXCLUDED.sampled_at, gauges = EXCLUDED.gauges
			WHERE runtime_host_sample.sampled_at < EXCLUDED.sampled_at`, runtimeIDs, values)
	if err != nil {
		slog.WarnContext(ctx, "could not store runtime host sample", "error", err)
	}
}

type hostMetricPoint struct {
	Machine string          `json:"machine"`
	At      time.Time       `json:"at"`
	Gauges  json.RawMessage `json:"gauges"`
}

func (h *Handler) GetHostMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !middleware.IsLoginSession(r.Context()) {
		writeError(w, http.StatusForbidden, "host metrics require a signed-in session")
		return
	}
	workspaceID := h.resolveWorkspaceID(r)
	member, ok := h.workspaceMember(w, r, workspaceID)
	if !ok {
		return
	}
	if !capability.Can(member.Role, capability.RuntimeHostMetricsRead, capability.Resource{Visible: true}) {
		writeError(w, http.StatusForbidden, "host metrics are unavailable")
		return
	}

	machine, period := r.URL.Query().Get("machine"), r.URL.Query().Get("range")
	var rows pgx.Rows
	var err error
	if machine == "" && period == "" {
		rows, err = h.DB.Query(r.Context(), `SELECT DISTINCT ON (machine) machine, sampled_at, gauges
			FROM runtime_host_sample WHERE workspace_id = $1 AND coarse AND bucket > now() - interval '7 days'
			ORDER BY machine, bucket DESC`, member.WorkspaceID)
	} else {
		duration := map[string]time.Duration{"1h": time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}[period]
		if machine == "" || duration == 0 {
			writeError(w, http.StatusBadRequest, "machine and a range of 1h, 24h or 7d are required")
			return
		}
		rows, err = h.DB.Query(r.Context(), `SELECT machine, sampled_at, gauges FROM runtime_host_sample
			WHERE workspace_id = $1 AND machine = $2 AND coarse = $3 AND bucket >= $4
			ORDER BY bucket`, member.WorkspaceID, machine, period != "1h", time.Now().Add(-duration))
	}
	if err == nil {
		points, scanErr := pgx.CollectRows(rows, pgx.RowToStructByPos[hostMetricPoint])
		if scanErr == nil {
			writeJSON(w, http.StatusOK, points)
			return
		}
	}
	writeError(w, http.StatusInternalServerError, "could not load host metrics")
}
