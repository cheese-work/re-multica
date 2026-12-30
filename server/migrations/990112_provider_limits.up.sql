-- old-version-safe: additive functions only, unused by older binaries.
-- A human policy is independent of runtime health and meter snapshots.
CREATE FUNCTION active_provider_limit(cfg jsonb, vendor text, at_time timestamptz)
RETURNS jsonb LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN cfg->'enabled' = 'true'::jsonb
        AND cfg->vendor->>'mode' IN ('stop','saver')
        AND (cfg->vendor->>'until')::timestamptz > at_time
        THEN cfg->vendor END
$$;

-- Like pilot_route_allows, accept structurally identical queue and runtime
-- rows in isolated schemas, without binding to the public table type OIDs.
CREATE FUNCTION provider_wait_reason(t record, r record)
RETURNS text LANGUAGE plpgsql STABLE AS $$
DECLARE
    policy jsonb;
BEGIN
    SELECT active_provider_limit(w.settings->'provider_limits', r.provider, statement_timestamp())
    INTO policy FROM workspace w WHERE w.id = r.workspace_id;
    IF policy->>'mode' = 'stop' THEN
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
