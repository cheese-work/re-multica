ALTER TABLE workspace ADD COLUMN IF NOT EXISTS stopped boolean NOT NULL DEFAULT false;
ALTER TABLE workspace ADD COLUMN stop_revision bigint NOT NULL DEFAULT 0;

-- Share the Stop lock without blocking ordinary workspace writes. The second
-- statement reads a fresh snapshot after any concurrent Stop update commits.
CREATE FUNCTION workspace_accepts_new_runs(workspace_id uuid) RETURNS boolean
LANGUAGE sql VOLATILE AS $$
    SELECT pg_advisory_xact_lock_shared(hashtextextended('workspace-stop:' || workspace_id::text, 0));
    SELECT NOT w.stopped FROM workspace w WHERE w.id = workspace_id;
$$;
