DROP TRIGGER IF EXISTS capture_comment_insert_wakeup ON comment;
DROP TRIGGER IF EXISTS capture_comment_wakeup ON comment;
CREATE TRIGGER capture_comment_wakeup
AFTER INSERT OR UPDATE OR DELETE ON comment
FOR EACH ROW EXECUTE FUNCTION capture_comment_wakeup();
