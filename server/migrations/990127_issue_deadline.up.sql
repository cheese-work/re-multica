-- old-version-safe: the legacy issue.due_date remains the calendar-day value.
CREATE TABLE issue_deadline (
    issue_id uuid PRIMARY KEY,
    workspace_id uuid NOT NULL,
    due_time time,
    basis text NOT NULL,
    member_set boolean NOT NULL,
    wakeup_id uuid
);

CREATE FUNCTION delete_issue_deadline() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE issue_wakeup w
    SET enabled=false, disabled_at=now(), next_fire_at=NULL, revision=w.revision+1
    FROM issue_deadline d
    WHERE d.issue_id=OLD.id AND d.workspace_id=OLD.workspace_id AND w.id=d.wakeup_id;
    DELETE FROM issue_deadline WHERE issue_id = OLD.id AND workspace_id = OLD.workspace_id;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER issue_deadline_delete AFTER DELETE ON issue
FOR EACH ROW EXECUTE FUNCTION delete_issue_deadline();

-- Clearing or changing the day through a date-only writer discards its old time.
CREATE TRIGGER issue_deadline_day_change BEFORE UPDATE OF due_date ON issue
FOR EACH ROW WHEN (OLD.due_date IS NOT NULL AND OLD.due_date IS DISTINCT FROM NEW.due_date)
EXECUTE FUNCTION delete_issue_deadline();
