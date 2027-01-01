-- old-version-safe: adds a nullable field without a backfill. The status trigger only updates that new field, which older writers omit.
SET LOCAL lock_timeout = '2s';

ALTER TABLE issue ADD COLUMN experience_card jsonb;

CREATE FUNCTION consume_issue_experience_card() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.experience_card := jsonb_set(NEW.experience_card, '{fresh}', 'false'::jsonb);
    RETURN NEW;
END
$$;

CREATE TRIGGER consume_issue_experience_card
BEFORE UPDATE OF status ON issue
FOR EACH ROW WHEN (
    NEW.experience_card IS NOT NULL
    AND OLD.status IS DISTINCT FROM NEW.status
    AND issue_effective_status(NEW.workspace_id, NEW.status) = 'done'
    AND issue_effective_status(OLD.workspace_id, OLD.status) <> 'done'
)
EXECUTE FUNCTION consume_issue_experience_card();
