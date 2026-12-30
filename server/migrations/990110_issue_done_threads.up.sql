-- old-version-safe: uses existing comment resolution fields and issue status semantics, with no backfill.
SET LOCAL lock_timeout = '2s';

CREATE FUNCTION resolve_agent_threads_on_issue_done() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- Walk replies as well as roots. A human reply or question at any depth
    -- protects the whole thread. The issue write serializes comment creation.
    WITH RECURSIVE thread_comments AS (
        SELECT c.id AS root_id, c.*
        FROM comment c
        WHERE c.workspace_id = NEW.workspace_id AND c.issue_id = NEW.id AND c.parent_id IS NULL
        UNION ALL
        SELECT thread.root_id, reply.*
        FROM thread_comments thread
        JOIN comment reply ON reply.parent_id = thread.id
        WHERE reply.workspace_id = NEW.workspace_id AND reply.issue_id = NEW.id
    ),
    final_result AS (
        -- Results can be replies in older hand-off threads. There is no
        -- final-result flag, so keep the newest live agent discussion open.
        SELECT root_id
        FROM thread_comments
        WHERE author_type = 'agent' AND type = 'comment' AND deleted_at IS NULL AND question IS NULL
        ORDER BY created_at DESC, id DESC
        LIMIT 1
    ),
    eligible_roots AS (
        SELECT root_id
        FROM thread_comments
        GROUP BY root_id
        HAVING NOT bool_or(
            author_type <> 'agent'
            OR resolved_at IS NOT NULL
            OR content LIKE '%](mention://member/%'
            OR content LIKE '%](mention://all/%'
            OR (question IS NOT NULL AND (
                question_answered_at IS NULL OR question->>'closed_by_issue' IS NOT DISTINCT FROM 'true'
            ))
        )
    )
    UPDATE comment root
    SET resolved_at = now(), resolved_by_type = 'system', resolved_by_id = NEW.id,
        revision = root.revision + 1, updated_at = now()
    FROM eligible_roots eligible
    WHERE root.id = eligible.root_id AND root.deleted_at IS NULL AND root.resolved_at IS NULL
      AND NOT EXISTS (SELECT 1 FROM final_result WHERE final_result.root_id = root.id);
    RETURN NEW;
END $$;

CREATE TRIGGER resolve_agent_threads_on_issue_done
AFTER UPDATE OF status ON issue
FOR EACH ROW WHEN (
    OLD.status IS DISTINCT FROM NEW.status
    AND issue_effective_status(NEW.workspace_id, NEW.status) = 'done'
    AND issue_effective_status(OLD.workspace_id, OLD.status) <> 'done'
)
EXECUTE FUNCTION resolve_agent_threads_on_issue_done();
