-- A proposal targets one agent or the workspace's own settings (RC-336).
ALTER TABLE agent_config_proposal ADD COLUMN IF NOT EXISTS target_kind TEXT NOT NULL DEFAULT 'agent';
ALTER TABLE agent_config_proposal ALTER COLUMN target_agent_id DROP NOT NULL;
ALTER TABLE agent_config_proposal DROP CONSTRAINT IF EXISTS agent_config_proposal_target_check;
ALTER TABLE agent_config_proposal ADD CONSTRAINT agent_config_proposal_target_check CHECK (
    (target_kind = 'agent' AND target_agent_id IS NOT NULL) OR (target_kind = 'workspace' AND target_agent_id IS NULL));
