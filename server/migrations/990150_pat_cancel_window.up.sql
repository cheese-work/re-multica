-- old-version-safe: adds an optional field and only guards transactions that stamp a PAT.
SET LOCAL lock_timeout = '2s';

ALTER TABLE personal_access_token ADD COLUMN cancelled_run_times timestamptz[];

CREATE FUNCTION guard_pat_run_cancellation() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    token_setting text := NULLIF(current_setting('multica.cancel_pat_id', true), '');
    named_chat_id uuid := NULLIF(current_setting('multica.cancel_chat_id', true), '')::uuid;
    cancelled_at timestamptz := statement_timestamp();
BEGIN
    IF token_setting IS NULL THEN
        RETURN NEW;
    END IF;
    IF token_setting = 'missing' THEN
        RAISE EXCEPTION USING ERRCODE = 'MC003', MESSAGE = 'personal access token identity is required to cancel runs';
    END IF;
    IF (OLD.chat_session_id IS NOT NULL AND OLD.chat_session_id IS DISTINCT FROM named_chat_id)
        OR (NEW.chat_session_id IS NOT NULL AND NEW.chat_session_id IS DISTINCT FROM named_chat_id) THEN
        RAISE EXCEPTION USING ERRCODE = 'MC001', MESSAGE = 'personal access token cancellation requires the matching chat_session_id for a chat run';
    END IF;
    UPDATE personal_access_token
    SET cancelled_run_times = ARRAY(
        SELECT stamp FROM unnest(cancelled_run_times) AS stamp
        WHERE stamp > cancelled_at - interval '10 minutes'
    ) || cancelled_at
    WHERE id = token_setting::uuid AND NOT revoked
      AND cardinality(ARRAY(
          SELECT stamp FROM unnest(cancelled_run_times) AS stamp
          WHERE stamp > cancelled_at - interval '10 minutes'
      )) < 3;
    IF NOT FOUND THEN
        RAISE EXCEPTION USING ERRCODE = 'MC002', MESSAGE = 'personal access token limit: 3 run cancellations per 10 minutes';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER guard_pat_run_cancellation
AFTER UPDATE ON agent_task_queue
FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status AND NEW.status = 'cancelled')
EXECUTE FUNCTION guard_pat_run_cancellation();
