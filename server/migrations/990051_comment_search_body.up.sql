-- old-version-safe: Adds derived storage and a trigger that maintains it without changing existing comment rows or application queries.
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '4s';

CREATE TABLE comment_search_body (
    comment_id uuid PRIMARY KEY,
    issue_id uuid NOT NULL,
    workspace_id uuid NOT NULL,
    folded_content text NOT NULL
);

CREATE FUNCTION sync_comment_search_body() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        DELETE FROM comment_search_body WHERE comment_id = OLD.id;
        RETURN OLD;
    END IF;
    IF TG_OP = 'UPDATE' AND OLD.id <> NEW.id THEN
        DELETE FROM comment_search_body WHERE comment_id = OLD.id;
    END IF;
    INSERT INTO comment_search_body (comment_id, issue_id, workspace_id, folded_content)
    VALUES (NEW.id, NEW.issue_id, NEW.workspace_id, public.search_fold(lower(NEW.content)))
    ON CONFLICT (comment_id) DO UPDATE
    SET issue_id = EXCLUDED.issue_id, workspace_id = EXCLUDED.workspace_id,
        folded_content = EXCLUDED.folded_content;
    RETURN NEW;
END;
$$;

CREATE TRIGGER trg_sync_comment_search_body
AFTER INSERT OR UPDATE OF id, issue_id, workspace_id, content OR DELETE ON comment
FOR EACH ROW EXECUTE FUNCTION sync_comment_search_body();
