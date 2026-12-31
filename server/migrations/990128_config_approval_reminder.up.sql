-- old-version-safe: isolated reminder state unused by previous servers.
CREATE TABLE config_approval_reminder (
    proposal_id uuid PRIMARY KEY REFERENCES agent_config_proposal (id) ON DELETE CASCADE,
    next_at timestamptz NOT NULL
);
