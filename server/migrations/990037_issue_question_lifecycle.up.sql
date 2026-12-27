-- old-version-safe: Uses existing question timestamps and inbox types; 070d6afc reads and guarded writes remain compatible with the trigger retained after image rollback.
-- RC-910: shared dismissal writes, without touching existing questions.
CREATE FUNCTION dismiss_comment_question(p_id uuid, p_workspace_id uuid)
RETURNS SETOF comment LANGUAGE sql AS $$
 UPDATE comment SET question_answered_at = now(), question_answer_comment_id = NULL,
 revision = revision + 1, updated_at = now()
 WHERE id = p_id AND workspace_id = p_workspace_id AND question IS NOT NULL
 AND question_answered_at IS NULL AND deleted_at IS NULL
 RETURNING *;
$$;

CREATE FUNCTION follow_up_dismissed_question(p_workspace_id uuid, p_issue_id uuid, p_dismissed_by uuid, p_comment_id text)
RETURNS SETOF uuid LANGUAGE sql AS $$
 UPDATE inbox_item SET type = 'question_follow_up',
 read = read OR COALESCE(inbox_item.recipient_id = p_dismissed_by, false)
 WHERE workspace_id = p_workspace_id AND issue_id = p_issue_id
 AND recipient_type = 'member' AND type = 'agent_question' AND NOT archived
 AND details->>'comment_id' = p_comment_id
 RETURNING inbox_item.recipient_id;
$$;

CREATE FUNCTION sync_issue_question_lifecycle() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE q comment;
BEGIN
 IF issue_effective_status(NEW.workspace_id, NEW.status) IN ('done', 'cancelled') THEN
  FOR q IN SELECT * FROM comment WHERE issue_id = NEW.id AND workspace_id = NEW.workspace_id
   AND author_type = 'agent' AND question IS NOT NULL AND question_answered_at IS NULL
   AND deleted_at IS NULL ORDER BY id
  LOOP
   PERFORM dismiss_comment_question(q.id, q.workspace_id);
   UPDATE comment SET question = question || '{"closed_by_issue":true}'::jsonb WHERE id = q.id;
   -- Record only reminders actually converted, preserving personal read/snooze/archive state.
   UPDATE inbox_item SET details = details || '{"issue_closed_question":true}'::jsonb
   WHERE workspace_id = NEW.workspace_id AND issue_id = NEW.id AND recipient_type = 'member'
   AND type = 'agent_question' AND NOT archived AND details->>'comment_id' = q.id::text;
   PERFORM follow_up_dismissed_question(q.workspace_id, q.issue_id, NULL, q.id::text);
  END LOOP;
 ELSE
  FOR q IN UPDATE comment SET question_answered_at = NULL,
   question = question - 'closed_by_issue', revision = revision + 1, updated_at = now()
   WHERE workspace_id = NEW.workspace_id AND issue_id = NEW.id AND deleted_at IS NULL
   AND question->>'closed_by_issue' = 'true' AND question_answer_comment_id IS NULL
   RETURNING *
  LOOP
   UPDATE inbox_item SET type = 'agent_question', details = details - 'issue_closed_question'
   WHERE workspace_id = NEW.workspace_id AND issue_id = NEW.id
   AND type = 'question_follow_up' AND details->>'comment_id' = q.id::text
   AND details->>'issue_closed_question' = 'true';
  END LOOP;
 END IF;
 RETURN NEW;
END $$;

CREATE TRIGGER sync_issue_question_lifecycle AFTER UPDATE OF status ON issue
FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status)
EXECUTE FUNCTION sync_issue_question_lifecycle();
