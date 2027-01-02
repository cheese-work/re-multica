-- Compare provider-level predictions with observed run outcomes.
-- psql "$DATABASE_URL" -v workspace_id=<uuid> -v since=<ISO-8601-timestamp> \
--   -v until=<ISO-8601-timestamp> -f scripts/metrics/provider_saver_report.sql
-- Use a read-only connection. Choose bounds after the first provider log tick.
BEGIN TRANSACTION READ ONLY;

WITH ticks AS (
    SELECT p.provider, (b.detail #>> '{evaluation,at}')::timestamptz AS observed_at,
           (p.decision->>'saver')::boolean AS saver, p.decision->>'decision' AS decision
    FROM burn_decision b
    CROSS JOIN LATERAL jsonb_each(b.detail->'providers') AS p(provider, decision)
    WHERE b.workspace_id = :'workspace_id'::uuid
      AND b.at >= :'since'::timestamptz - interval '15 minutes'
      AND b.at < :'until'::timestamptz
), windows AS (
    SELECT *, least(
        lead(observed_at) OVER (PARTITION BY provider ORDER BY observed_at),
        observed_at + interval '15 minutes'
    ) AS ends_at
    FROM ticks
), outcomes AS (
    SELECT rt.provider, t.completed_at,
           t.status = 'failed' AND t.failure_reason = 'agent_error.provider_quota_limit' AS quota_failed
    FROM agent_task_queue t
    JOIN agent_runtime rt ON rt.id = t.runtime_id
    WHERE rt.workspace_id = :'workspace_id'::uuid AND rt.provider IN ('claude', 'codex')
      AND t.completed_at >= :'since'::timestamptz AND t.completed_at < :'until'::timestamptz
      AND (t.status = 'completed' OR (t.status = 'failed' AND t.failure_reason = 'agent_error.provider_quota_limit'))
), scored AS (
    SELECT w.provider, CASE
        WHEN bool_or(o.quota_failed) AND w.saver THEN 'hit'
        WHEN bool_or(o.quota_failed) THEN 'miss'
        WHEN w.saver AND count(o.completed_at) > 0 THEN 'false_alarm'
        WHEN count(o.completed_at) = 0 THEN 'no_run_evidence'
        WHEN w.decision = 'unknown' THEN 'unknown_with_success'
        ELSE 'normal_with_success'
    END AS outcome
    FROM windows w
    LEFT JOIN outcomes o ON o.provider = w.provider AND o.completed_at >= w.observed_at AND o.completed_at < w.ends_at
    -- Score only complete windows. Completions are evidence for the provider,
    -- not a claim that the run used any particular gateway account.
    WHERE w.observed_at >= :'since'::timestamptz AND w.ends_at <= :'until'::timestamptz
    GROUP BY w.provider, w.observed_at, w.saver, w.decision
), uncovered AS (
    SELECT o.provider, count(*) AS quota_failures_outside_scored_windows
    FROM outcomes o
    WHERE o.quota_failed AND NOT EXISTS (
        SELECT 1 FROM windows w WHERE w.provider = o.provider
          AND w.observed_at >= :'since'::timestamptz AND w.ends_at <= :'until'::timestamptz
          AND o.completed_at >= w.observed_at AND o.completed_at < w.ends_at
    )
    GROUP BY o.provider
)
SELECT providers.provider,
       count(*) FILTER (WHERE s.outcome = 'hit') AS hits,
       count(*) FILTER (WHERE s.outcome = 'miss') AS misses,
       count(*) FILTER (WHERE s.outcome = 'false_alarm') AS false_alarms,
       count(*) FILTER (WHERE s.outcome = 'no_run_evidence') AS no_run_evidence,
       count(*) FILTER (WHERE s.outcome = 'unknown_with_success') AS unknown_with_success,
       count(*) FILTER (WHERE s.outcome = 'normal_with_success') AS normal_with_success,
       coalesce(u.quota_failures_outside_scored_windows, 0) AS quota_failures_outside_scored_windows
FROM (VALUES ('claude'), ('codex')) AS providers(provider)
LEFT JOIN scored s USING (provider)
LEFT JOIN uncovered u USING (provider)
GROUP BY providers.provider, u.quota_failures_outside_scored_windows
ORDER BY providers.provider;

COMMIT;
