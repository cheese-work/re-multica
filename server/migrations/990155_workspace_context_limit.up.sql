-- old-version-safe: Existing reads, writes of contexts up to 5500 characters, shorter or unchanged contexts, and other settings still work. A refused write stores nothing; the previous server returns a generic HTTP 500 (409 for setup copy) until the new server maps it to 422.
CREATE FUNCTION guard_workspace_context_limit() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    context_limit CONSTANT integer := 5500;
    proposed_length integer := COALESCE(char_length(NEW.context), 0);
    stored_length integer := 0;
BEGIN
    IF proposed_length <= context_limit THEN
        RETURN NEW;
    END IF;

    IF TG_OP = 'UPDATE' THEN
        stored_length := COALESCE(char_length(OLD.context), 0);
        IF NEW.context IS NOT DISTINCT FROM OLD.context OR proposed_length < stored_length THEN
            RETURN NEW;
        END IF;
    END IF;

    RAISE EXCEPTION USING
        ERRCODE = 'check_violation',
        CONSTRAINT = 'workspace_context_limit',
        MESSAGE = format(
            'Workspace context limit is %s characters. Saved length is %s. Shorten the draft by at least %s to save.',
            context_limit, stored_length, proposed_length - GREATEST(context_limit, stored_length - 1)
        );
END;
$$;

-- PostgreSQL takes the row lock before invoking this update trigger, so OLD
-- includes any preceding committed write even if this statement had to wait.
CREATE TRIGGER guard_workspace_context_limit
BEFORE INSERT OR UPDATE OF context ON workspace
FOR EACH ROW EXECUTE FUNCTION guard_workspace_context_limit();
