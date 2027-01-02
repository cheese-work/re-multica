ALTER TABLE agent_queue_stall
    ADD COLUMN IF NOT EXISTS incident_id uuid,
    ADD COLUMN IF NOT EXISTS action_notified boolean NOT NULL DEFAULT false;
