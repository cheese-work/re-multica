CREATE TABLE comment_code_verification (
    comment_id uuid NOT NULL,
    sha256 text NOT NULL,
    language text NOT NULL,
    host text NOT NULL,
    run_user text NOT NULL,
    author_lab text NOT NULL,
    task_id uuid UNIQUE,
    verdict jsonb,
    PRIMARY KEY (comment_id, sha256, language, host, run_user)
);

CREATE FUNCTION delete_comment_code_verifications() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR NEW.deleted_at IS NOT NULL THEN
        DELETE FROM comment_code_verification WHERE comment_id = OLD.id;
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER delete_comment_code_verifications
    AFTER DELETE OR UPDATE OF deleted_at ON comment
    FOR EACH ROW EXECUTE FUNCTION delete_comment_code_verifications();
