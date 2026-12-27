ALTER TABLE IF EXISTS agent_review_pass DROP COLUMN IF EXISTS retry_at;
ALTER TABLE IF EXISTS agent_review_pass DROP COLUMN IF EXISTS clean_session_reason;
ALTER TABLE IF EXISTS agent_review_pass DROP COLUMN IF EXISTS last_status_key;
ALTER TABLE IF EXISTS agent_review_pass DROP COLUMN IF EXISTS retry_attempts;
ALTER TABLE IF EXISTS agent_review_pass DROP COLUMN IF EXISTS generation;
