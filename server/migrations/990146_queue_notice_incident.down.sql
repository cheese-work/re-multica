ALTER TABLE agent_queue_stall
    DROP COLUMN IF EXISTS action_notified,
    DROP COLUMN IF EXISTS incident_id;
