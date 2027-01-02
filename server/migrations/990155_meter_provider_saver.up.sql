-- old-version-safe: preserve the admission signature and default to the existing human policy.
CREATE FUNCTION workspace_provider_limit(settings jsonb, vendor text, at_time timestamptz)
RETURNS jsonb LANGUAGE sql STABLE AS $$
    SELECT CASE
        -- Presence is intentional, including explicitly saved normal.
        WHEN (settings->'provider_limits') ? vendor THEN
            active_provider_limit(settings->'provider_limits', vendor, at_time)
        WHEN settings->'provider_saver_auto' = 'true'::jsonb
             AND settings->'meter_provider_limits'->vendor->>'source' = 'quota_meter'
             AND settings->'meter_provider_limits'->vendor->>'mode' = 'saver'
             AND (settings->'meter_provider_limits'->vendor->>'until')::timestamptz > at_time
             THEN settings->'meter_provider_limits'->vendor
        END
$$;

CREATE OR REPLACE FUNCTION provider_wait_reason(t record, r record)
RETURNS text LANGUAGE plpgsql STABLE AS $$
DECLARE
    policy jsonb;
BEGIN
    SELECT workspace_provider_limit(w.settings, r.provider, statement_timestamp())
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
