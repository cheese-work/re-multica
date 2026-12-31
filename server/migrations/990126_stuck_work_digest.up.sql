-- old-version-safe: adds isolated notice state tables and a read-only function unused by previous servers.
CREATE TABLE stuck_work_digest (
    workspace_id uuid NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    recipient_id uuid NOT NULL REFERENCES "user"(id) ON DELETE CASCADE,
    digest_day date NOT NULL,
    stuck_count integer NOT NULL,
    PRIMARY KEY (workspace_id, recipient_id)
);

CREATE TABLE scheduled_autopilot_alert (
    autopilot_id uuid PRIMARY KEY REFERENCES autopilot(id) ON DELETE CASCADE,
    incident text NOT NULL
);

-- A saved notice can outlive a project grant or the source issue. The body is
-- a snapshot, so hide the entire notice if any embedded reference is now hidden.
CREATE FUNCTION stuck_work_notice_visible(ws uuid, viewer uuid, facts jsonb) RETURNS boolean
LANGUAGE sql STABLE AS $$
    SELECT NOT EXISTS (
        SELECT 1
        FROM jsonb_array_elements_text(COALESCE(facts->'issue_ids', '[]'::jsonb)) ref(id)
        LEFT JOIN issue i ON i.id = ref.id::uuid AND i.workspace_id = ws
        LEFT JOIN project p ON p.id = i.project_id AND p.workspace_id = ws
        WHERE i.id IS NULL OR (p.visibility = 'private' AND NOT EXISTS (
            SELECT 1 FROM project_member m
            WHERE m.workspace_id = ws AND m.project_id = p.id AND m.user_id = viewer
        ))
    ) AND (facts->>'autopilot_id' IS NULL OR EXISTS (
        SELECT 1 FROM autopilot a
        LEFT JOIN project p ON p.id = a.project_id AND p.workspace_id = ws
        WHERE a.id = (facts->>'autopilot_id')::uuid AND a.workspace_id = ws
          AND (p.visibility IS DISTINCT FROM 'private' OR EXISTS (
              SELECT 1 FROM project_member m
              WHERE m.workspace_id = ws AND m.project_id = p.id AND m.user_id = viewer
          ))
    ));
$$;
