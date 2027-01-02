-- old-version-safe: excludes only new server-authored Docs lint reports from insert wakeups.
DROP TRIGGER IF EXISTS capture_comment_wakeup ON comment;
CREATE TRIGGER capture_comment_wakeup
AFTER UPDATE OR DELETE ON comment
FOR EACH ROW EXECUTE FUNCTION capture_comment_wakeup();

CREATE TRIGGER capture_comment_insert_wakeup
AFTER INSERT ON comment
FOR EACH ROW
WHEN (NOT (NEW.author_type = 'system' AND NEW.type = 'system'
    AND NEW.actor_source IS NOT DISTINCT FROM 'workspace_docs_lint'))
EXECUTE FUNCTION capture_comment_wakeup();
