DROP TRIGGER IF EXISTS sync_issue_question_lifecycle ON issue;
DROP FUNCTION IF EXISTS sync_issue_question_lifecycle();
DROP FUNCTION IF EXISTS follow_up_dismissed_question(uuid, uuid, uuid, text);
DROP FUNCTION IF EXISTS dismiss_comment_question(uuid, uuid);
