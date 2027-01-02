UPDATE issue_wakeup w SET enabled=false, disabled_at=now(), next_fire_at=NULL, revision=w.revision+1
FROM issue_deadline d WHERE d.wakeup_id=w.id;
DROP TRIGGER IF EXISTS issue_deadline_day_change ON issue;
DROP TRIGGER IF EXISTS issue_deadline_delete ON issue;
DROP FUNCTION IF EXISTS delete_issue_deadline();
DROP TABLE IF EXISTS issue_deadline;
