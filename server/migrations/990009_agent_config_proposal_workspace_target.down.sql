-- Workspace settings proposals have no agent target, so rolling back drops them.
DELETE FROM agent_config_proposal WHERE target_kind = 'workspace';
ALTER TABLE agent_config_proposal DROP CONSTRAINT IF EXISTS agent_config_proposal_target_check;
ALTER TABLE agent_config_proposal ALTER COLUMN target_agent_id SET NOT NULL;
ALTER TABLE agent_config_proposal DROP COLUMN IF EXISTS target_kind;
