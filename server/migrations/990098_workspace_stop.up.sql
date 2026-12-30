ALTER TABLE workspace ADD COLUMN IF NOT EXISTS stopped boolean NOT NULL DEFAULT false;
ALTER TABLE workspace ADD COLUMN stop_revision bigint NOT NULL DEFAULT 0;

-- Enqueue and claim serialize with the Stop update. The lock is held by the
-- writing statement, including enqueue paths that run in autocommit.
CREATE FUNCTION workspace_accepts_new_runs(workspace_id uuid) RETURNS boolean
LANGUAGE sql VOLATILE AS $$
    SELECT NOT w.stopped FROM workspace w WHERE w.id = workspace_id FOR SHARE;
$$;
