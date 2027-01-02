-- name: CreateAgentConfigProposal :one
INSERT INTO agent_config_proposal (
    workspace_id, target_agent_id, requester_agent_id, task_id, source_kind, source_id,
    request_key, input_digest, changes, reason, before_hash, operation, expires_at, approval_generation
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
ON CONFLICT (workspace_id, task_id, request_key) DO NOTHING
RETURNING *;

-- name: GetAgentConfigProposalByRequestKey :one
SELECT * FROM agent_config_proposal
WHERE workspace_id = $1 AND task_id = $2 AND request_key = $3;

-- name: GetRepoAddApproval :one
SELECT * FROM agent_config_proposal
WHERE id = $1 AND workspace_id = $2 AND operation = 'workspace.repo.add.v1';

-- name: GetConfigApproval :one
SELECT * FROM agent_config_proposal
WHERE id = $1 AND workspace_id = $2 AND operation IN ('workspace.repo.add.v1', 'agent.task-cap.update.v1', 'agent.model-args.update.v1', 'agent.model-args.resend.v1', 'agent.runtime-order.update.v1', 'agent.profile.update.v1', 'workspace.settings.patch.v1', 'machine.pause.update.v1');

-- name: RecordConfigApproval :one
UPDATE agent_config_proposal
SET status = 'applied', applied_by = $2, applied_at = clock_timestamp()
WHERE id = $1 AND operation = $3
    AND status = CASE WHEN operation = 'agent.model-args.resend.v1' THEN 'approved_awaiting_caller' ELSE 'pending' END
    AND expires_at > clock_timestamp()
RETURNING *;

-- name: DeclineWorkspaceConfigApproval :execrows
UPDATE agent_config_proposal
SET status = 'declined'
WHERE id = @id AND workspace_id = @workspace_id AND operation IN ('workspace.repo.add.v1', 'agent.profile.update.v1', 'workspace.settings.patch.v1', 'machine.pause.update.v1')
    AND approval_generation = @approval_generation AND status = 'pending'
    AND expires_at > clock_timestamp();

-- name: RecordConfigAwaitingCaller :one
UPDATE agent_config_proposal
SET status = 'approved_awaiting_caller', approved_by = $2, approval_period_id = $3,
    expires_at = LEAST(expires_at, clock_timestamp() + interval '5 minutes')
WHERE id = $1 AND operation = 'agent.model-args.resend.v1' AND status = 'pending'
    AND expires_at > clock_timestamp()
RETURNING *;
