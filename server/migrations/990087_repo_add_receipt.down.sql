DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM agent_config_proposal WHERE applied_at IS NOT NULL OR applied_by IS NOT NULL) THEN
        RAISE EXCEPTION 'repository approval receipts must be retained during rollback';
    END IF;
END
$$;

ALTER TABLE agent_config_proposal
    DROP COLUMN IF EXISTS applied_by,
    DROP COLUMN IF EXISTS applied_at;
