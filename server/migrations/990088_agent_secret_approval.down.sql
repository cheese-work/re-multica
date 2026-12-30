DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM agent_config_proposal WHERE approved_by IS NOT NULL) THEN
        RAISE EXCEPTION 'secret approval evidence must be retained during rollback';
    END IF;
END
$$;

ALTER TABLE agent_config_proposal DROP COLUMN approved_by, DROP COLUMN approval_period_id;
