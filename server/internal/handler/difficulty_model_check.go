package handler

import (
	"context"
	"log/slog"
	"time"
)

// CheckDifficultyModels compares fresh, opted-in claims with terminal usage.
// A resumed session or a recorded refusal can legitimately use another model.
func (h *Handler) CheckDifficultyModels(ctx context.Context, at time.Time) (int, error) {
	rows, err := h.DB.Query(ctx, `SELECT q.id::text, u.model, anomaly
	FROM agent_task_queue q
	JOIN task_usage u ON u.task_id=q.id
	CROSS JOIN LATERAL (SELECT q.context->'difficulty_routing' AS routing) r
	CROSS JOIN LATERAL (SELECT CASE
		WHEN r.routing->>'difficulty' IN ('easy','medium')
			AND u.model ~ '(^|[:/])gpt-6[.]3-astra$' THEN 'normal_run_on_astra'
		WHEN r.routing->>'reason' = 'astra_selected'
			AND u.model <> 'unknown'
			AND u.model !~ '(^|[:/])gpt-6[.]3-astra$' THEN 'unrecorded_astra_fallback'
		END AS anomaly) d
	WHERE q.status IN ('completed','failed','cancelled') AND q.completed_at >= $1 AND q.completed_at < $2
		AND r.routing->>'astra_enabled' = 'true'
		AND r.routing->>'reason' <> 'session_affinity'
		AND u.provider = 'codex' AND u.input_tokens + u.output_tokens + u.cache_read_tokens + u.cache_write_tokens > 0
		AND anomaly IS NOT NULL`, at.Add(-time.Hour), at)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id, model, anomaly string
		if err := rows.Scan(&id, &model, &anomaly); err != nil {
			return count, err
		}
		slog.Warn("difficulty model check", "task_id", id, "model", model, "anomaly", anomaly)
		count++
	}
	return count, rows.Err()
}
