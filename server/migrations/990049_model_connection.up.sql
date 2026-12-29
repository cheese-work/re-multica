CREATE TABLE model_connection (
    workspace_id uuid PRIMARY KEY,
    runtime_id uuid NOT NULL,
    pilot_generation bigint NOT NULL,
    credential bytea NOT NULL,
    enabled boolean NOT NULL DEFAULT false,
    revision bigint NOT NULL DEFAULT 1
);

CREATE TABLE model_run_budget (
    run_id uuid PRIMARY KEY,
    workspace_id uuid NOT NULL,
    reserved_microusd integer NOT NULL DEFAULT 0,
    busy_id uuid,
    busy_until timestamptz
);

CREATE TABLE model_run_lease (
    task_id uuid PRIMARY KEY,
    workspace_id uuid NOT NULL,
    runtime_id uuid NOT NULL,
    claim_at timestamptz NOT NULL,
    connection_revision bigint NOT NULL,
    budget_id uuid NOT NULL,
    token_digest bytea NOT NULL UNIQUE,
    issued_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    closed boolean NOT NULL DEFAULT false
);
