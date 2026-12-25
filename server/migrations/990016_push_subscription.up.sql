-- Web Push subscriptions (RC-568): one row per browser endpoint, owned by one
-- person across all workspaces. session_id is the `sid` of the login that
-- registered it; logout removes its rows. A sender must skip rows past
-- session_valid_until. No foreign keys: account deletion cleans up in the
-- application. Indexes follow in 990017-990019.
CREATE TABLE IF NOT EXISTS push_subscription (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id uuid NOT NULL,
    endpoint text NOT NULL,
    p256dh text NOT NULL,
    auth text NOT NULL,
    session_id text NOT NULL,
    session_valid_until timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
