CREATE TABLE workspace_setup (
 id uuid PRIMARY KEY,
 workspace_id uuid NOT NULL,
 owner_id uuid NOT NULL,
 idempotency_key text NOT NULL,
 body_fingerprint text NOT NULL,
 plan_revision text NOT NULL,
 target_id uuid NOT NULL,
 reserved_slug text UNIQUE,
 expires_at timestamptz NOT NULL,
 UNIQUE (owner_id, idempotency_key)
);
