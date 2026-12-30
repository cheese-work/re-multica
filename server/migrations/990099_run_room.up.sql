-- old-version-safe: nullable snapshots and a metadata-only default.
ALTER TABLE agent_task_queue
    ADD COLUMN run_project_id uuid,
    ADD COLUMN first_human_id uuid,
    ADD COLUMN run_project_resolved boolean NOT NULL DEFAULT false;

CREATE FUNCTION snapshot_agent_task_room() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    source_task_id uuid := COALESCE(NEW.retry_of_task_id, NEW.rerun_of_task_id,
        NEW.parent_task_id, NEW.delegated_from_task_id, NEW.escalation_for_task_id);
    run_workspace_id uuid;
    inherited_resolved boolean;
BEGIN
    SELECT workspace_id INTO run_workspace_id FROM agent WHERE id = NEW.agent_id;

    IF source_task_id IS NOT NULL THEN
        SELECT p.run_project_id, p.first_human_id, p.run_project_resolved
        INTO NEW.run_project_id, NEW.first_human_id, inherited_resolved
        FROM agent_task_queue p
        JOIN agent a ON a.id = p.agent_id AND a.workspace_id = run_workspace_id
        WHERE p.id = source_task_id;
        NEW.run_project_resolved := COALESCE(inherited_resolved, false);
        RETURN NEW;
    END IF;

    NEW.first_human_id := CASE WHEN NEW.originator_source IN ('direct_human', 'trigger_owner')
                               THEN NEW.originator_user_id END;

    IF NEW.issue_id IS NOT NULL THEN
        SELECT project_id INTO NEW.run_project_id
        FROM issue WHERE id = NEW.issue_id AND workspace_id = run_workspace_id;
    ELSIF NEW.chat_session_id IS NOT NULL THEN
        SELECT project_id INTO NEW.run_project_id
        FROM chat_session WHERE id = NEW.chat_session_id AND workspace_id = run_workspace_id;
    ELSIF NEW.autopilot_run_id IS NOT NULL THEN
        SELECT a.project_id INTO NEW.run_project_id
        FROM autopilot_run r JOIN autopilot a ON a.id = r.autopilot_id
        WHERE r.id = NEW.autopilot_run_id AND a.workspace_id = run_workspace_id;
    ELSIF NEW.doc_id IS NOT NULL THEN
        SELECT project_id INTO NEW.run_project_id
        FROM doc WHERE id = NEW.doc_id AND workspace_id = run_workspace_id;
    ELSIF NEW.context->>'type' = 'quick_create'
        AND pg_input_is_valid(NEW.context->>'project_id', 'uuid') THEN
        SELECT id INTO NEW.run_project_id
        FROM project WHERE id = (NEW.context->>'project_id')::uuid AND workspace_id = run_workspace_id;
    ELSE
        RETURN NEW;
    END IF;
    NEW.run_project_resolved := FOUND;
    IF NEW.run_project_id IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM project WHERE id = NEW.run_project_id AND workspace_id = run_workspace_id
    ) THEN
        NEW.run_project_id := NULL;
        NEW.run_project_resolved := false;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER snapshot_agent_task_room
    BEFORE INSERT ON agent_task_queue
    FOR EACH ROW EXECUTE FUNCTION snapshot_agent_task_room();
