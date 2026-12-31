CREATE TABLE IF NOT EXISTS instance_email_revision (
    version bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    settings jsonb NOT NULL,
    actor_id uuid NOT NULL,
    actor_email text NOT NULL,
    changed_at timestamptz NOT NULL DEFAULT now(),
    fallback boolean NOT NULL DEFAULT false
);

CREATE TABLE IF NOT EXISTS instance_email_test (
    actor_id uuid PRIMARY KEY,
    sender text NOT NULL,
    version bigint NOT NULL,
    attempt uuid NOT NULL,
    accepted_at timestamptz
);
