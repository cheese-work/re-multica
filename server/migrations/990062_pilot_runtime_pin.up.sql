-- old-version-safe: With no pin provisioning, the table is empty and queue stamps stay NULL.
CREATE TABLE pilot_runtime_pin (
    workspace_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    agent_id uuid NOT NULL,
    runtime_id uuid NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    model text NOT NULL CHECK (btrim(model) <> ''),
    PRIMARY KEY (workspace_id, issue_id, agent_id),
    UNIQUE (runtime_id, issue_id, agent_id)
);

ALTER TABLE agent_task_queue
    ADD COLUMN pilot_runtime_id uuid,
    ADD COLUMN pilot_generation bigint,
    ADD COLUMN pilot_model text;

-- A single INSERT boundary covers direct, deferred, wakeup and retry writers.
-- Inherited stamps survive revocation and runtime deletion, so a retry of a
-- revoked attempt can never turn into a standard run on the current binding.
CREATE FUNCTION stamp_pilot_runtime_pin() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.issue_id IS NULL THEN
        RETURN NEW;
    END IF;

    SELECT t.pilot_runtime_id, t.pilot_generation, t.pilot_model
    INTO NEW.pilot_runtime_id, NEW.pilot_generation, NEW.pilot_model
    FROM agent_task_queue t
    WHERE t.id = COALESCE(NEW.retry_of_task_id, NEW.rerun_of_task_id)
      AND t.pilot_runtime_id IS NOT NULL;

    IF NOT FOUND THEN
        SELECT p.runtime_id, p.generation, p.model
        INTO NEW.pilot_runtime_id, NEW.pilot_generation, NEW.pilot_model
        FROM pilot_runtime_pin p
        JOIN issue i ON i.id = p.issue_id AND i.workspace_id = p.workspace_id
        JOIN agent a ON a.id = p.agent_id AND a.workspace_id = p.workspace_id
        WHERE p.issue_id = NEW.issue_id AND p.agent_id = NEW.agent_id
          AND p.workspace_id = i.workspace_id;
    END IF;

    IF NEW.pilot_runtime_id IS NOT NULL THEN
        NEW.runtime_id := NEW.pilot_runtime_id;
        NEW.force_fresh_session := true;
        NEW.session_id := NULL;
        NEW.work_dir := NULL;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER stamp_pilot_runtime_pin BEFORE INSERT ON agent_task_queue
FOR EACH ROW EXECUTE FUNCTION stamp_pilot_runtime_pin();

-- NULL runtime generation is the standard lane. A pin also closes that lane
-- for matching, already-queued work. Only transactional delivery/start take
-- a share lock on the pin, serializing with revocation of an existing pin.
CREATE FUNCTION pilot_route_allows(t record, r record, lock_pin boolean DEFAULT false)
RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN
    IF t.pilot_runtime_id IS NULL THEN
        RETURN r.pilot_generation IS NULL AND (t.issue_id IS NULL OR NOT EXISTS (
            SELECT 1 FROM pilot_runtime_pin p
            WHERE p.workspace_id = r.workspace_id AND p.issue_id = t.issue_id AND p.agent_id = t.agent_id
        ));
    END IF;
    IF (t.runtime_id = r.id AND t.pilot_runtime_id = r.id
        AND t.pilot_generation = r.pilot_generation AND r.provider = 'codex'
        AND r.visibility IN ('public', 'private') AND r.owner_id IS NOT NULL) IS NOT TRUE THEN
        RETURN false;
    END IF;
    IF lock_pin THEN
        PERFORM 1 FROM pilot_runtime_pin p
        WHERE p.workspace_id = r.workspace_id AND p.issue_id = t.issue_id AND p.agent_id = t.agent_id
        FOR SHARE;
    END IF;
    RETURN EXISTS (
        SELECT 1 FROM pilot_runtime_pin p
        JOIN issue i ON i.id = p.issue_id AND i.workspace_id = p.workspace_id
        JOIN agent a ON a.id = p.agent_id AND a.workspace_id = p.workspace_id
        WHERE p.workspace_id = r.workspace_id AND p.issue_id = t.issue_id AND p.agent_id = t.agent_id
          AND p.runtime_id = r.id AND p.generation = t.pilot_generation AND p.model = t.pilot_model
          AND (r.visibility = 'public' OR a.owner_id = r.owner_id OR a.owner_id = ANY(r.shared_with))
    );
END;
$$;
