-- old-version-safe: Existing daemon and task token inserts default to purpose='standard' with NULL pilot fields and satisfy both CHECKs. No issuer creates pilot tokens yet.
ALTER TABLE agent_runtime
    ADD COLUMN pilot_generation bigint CHECK (pilot_generation > 0);

ALTER TABLE daemon_token
    ADD COLUMN purpose text NOT NULL DEFAULT 'standard',
    ADD COLUMN pilot_runtime_id uuid,
    ADD COLUMN pilot_generation bigint,
    ADD CONSTRAINT daemon_token_pilot_scope CHECK (
        (purpose = 'standard' AND pilot_runtime_id IS NULL AND pilot_generation IS NULL)
        OR (purpose = 'pilot' AND owner_id IS NOT NULL AND pilot_runtime_id IS NOT NULL
            AND pilot_generation IS NOT NULL AND pilot_generation > 0)
    );

ALTER TABLE task_token
    ADD COLUMN purpose text NOT NULL DEFAULT 'standard',
    ADD COLUMN pilot_runtime_id uuid,
    ADD COLUMN pilot_generation bigint,
    ADD CONSTRAINT task_token_pilot_scope CHECK (
        (purpose = 'standard' AND pilot_runtime_id IS NULL AND pilot_generation IS NULL)
        OR (purpose = 'pilot' AND pilot_runtime_id IS NOT NULL
            AND pilot_generation IS NOT NULL AND pilot_generation > 0)
    );
