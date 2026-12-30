-- old-version-safe: additive functions only, unused by older binaries.
-- A human policy is independent of runtime health and meter snapshots.
CREATE FUNCTION active_provider_limit(cfg jsonb, vendor text, at_time timestamptz)
RETURNS jsonb LANGUAGE sql STABLE AS $$
    SELECT CASE WHEN cfg->'enabled' = 'true'::jsonb
        AND cfg->vendor->>'mode' IN ('stop','saver')
        AND (cfg->vendor->>'until')::timestamptz > at_time
        THEN cfg->vendor END
$$;

CREATE FUNCTION provider_wait_reason(t agent_task_queue, r agent_runtime)
RETURNS text LANGUAGE sql STABLE AS $$
    SELECT CASE
        WHEN policy->>'mode' = 'stop' THEN policy->>'reason'
        WHEN policy->>'mode' = 'saver' THEN
            CASE WHEN t.priority >= 3 OR t.originator_source = 'direct_human'
                OR t.workflow_step = 'agent_review'
                OR EXISTS (SELECT 1 FROM issue i WHERE i.id = t.issue_id
                    AND i.status = 'agent_review' AND i.assignee_type = 'agent'
                    AND i.assignee_id = t.agent_id)
            THEN NULL ELSE policy->>'reason' END
        END
    FROM (SELECT active_provider_limit(w.settings->'provider_limits', r.provider, statement_timestamp()) AS policy
          FROM workspace w WHERE w.id = r.workspace_id OFFSET 0) limits
$$;
