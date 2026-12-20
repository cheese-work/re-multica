-- name: CreateAgentConfigProposal :one
-- A repeated request key within one task inserts nothing; the caller then
-- reads the existing row and compares input digests.
INSERT INTO agent_config_proposal (
    workspace_id, target_agent_id, requester_agent_id, task_id, source_kind, source_id,
    request_key, input_digest, changes, reason, before_hash
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (workspace_id, task_id, request_key) DO NOTHING
RETURNING *;

-- name: GetAgentConfigProposalByRequestKey :one
SELECT * FROM agent_config_proposal
WHERE workspace_id = $1 AND task_id = $2 AND request_key = $3;
