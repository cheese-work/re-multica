-- name: GetLatestBurnDecision :one
SELECT * FROM burn_decision WHERE workspace_id = @workspace_id ORDER BY at DESC LIMIT 1;

-- name: InsertBurnDecision :exec
INSERT INTO burn_decision (workspace_id, at, pace, steps, urgent_only, enforced, detail)
VALUES (@workspace_id, @at, @pace, @steps, @urgent_only, @enforced, @detail)
ON CONFLICT (workspace_id, at) DO NOTHING;

-- name: PruneBurnDecisions :exec
DELETE FROM burn_decision WHERE workspace_id = @workspace_id AND at < @before;

-- name: GetMaxAgentConcurrency :one
SELECT COALESCE(max(max_concurrent_tasks), 1)::int FROM agent WHERE workspace_id = @workspace_id AND archived_at IS NULL;
