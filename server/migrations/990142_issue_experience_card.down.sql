DROP TRIGGER IF EXISTS consume_issue_experience_card ON issue;
DROP FUNCTION IF EXISTS consume_issue_experience_card();
ALTER TABLE issue DROP COLUMN IF EXISTS experience_card;
