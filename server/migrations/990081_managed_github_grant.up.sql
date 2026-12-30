-- old-version-safe: Creates a standalone grant table that the previous server never reads or writes.
-- Pending grants carry the run's security scope before the upstream request.
-- Workspace deletion marks these for revocation through member removal.
-- The worker retains outstanding credentials until revocation or expiry.
CREATE TABLE managed_github_grant (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL,
    project_id UUID,
    runtime_id UUID NOT NULL,
    agent_id UUID NOT NULL,
    task_id UUID NOT NULL,
    principals UUID[] NOT NULL,
    sealed_token BYTEA,
    expires_at TIMESTAMPTZ NOT NULL DEFAULT (now() + interval '1 hour'),
    pending_revoke BOOLEAN NOT NULL DEFAULT false,
    revocation_notified BOOLEAN NOT NULL DEFAULT false,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
