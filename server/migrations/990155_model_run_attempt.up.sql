-- old-version-safe: Adds a standalone attempt table. Previous servers keep using the existing lease and budget tables.
CREATE TABLE model_run_attempt (
    task_id uuid NOT NULL,
    claim_at timestamptz NOT NULL,
    model text NOT NULL,
    requests integer NOT NULL DEFAULT 0,
    pending integer NOT NULL DEFAULT 0,
    charge_microusd bigint DEFAULT 0,
    PRIMARY KEY (task_id, claim_at)
);
