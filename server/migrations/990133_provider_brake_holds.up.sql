-- old-version-safe: Keeps the existing function signature and admission behavior for policies without the new hold_agents field.
CREATE OR REPLACE FUNCTION provider_wait_reason(t record, r record)
RETURNS text LANGUAGE plpgsql STABLE AS $$
DECLARE
    policy jsonb;
BEGIN
    SELECT active_provider_limit(w.settings->'provider_limits', r.provider, statement_timestamp())
    INTO policy FROM workspace w WHERE w.id = r.workspace_id;
    IF policy->>'mode' = 'stop' OR (policy->'hold_agents') ? t.agent_id::text THEN
        RETURN policy->>'reason';
    ELSIF policy->>'mode' = 'saver' THEN
        IF t.priority >= 3 OR t.originator_source = 'direct_human'
            OR t.workflow_step = 'agent_review'
            OR EXISTS (SELECT 1 FROM issue i WHERE i.id = t.issue_id
                AND i.status = 'agent_review' AND i.assignee_type = 'agent'
                AND i.assignee_id = t.agent_id) THEN
            RETURN NULL;
        END IF;
        RETURN policy->>'reason';
    END IF;
    RETURN NULL;
END
$$;
