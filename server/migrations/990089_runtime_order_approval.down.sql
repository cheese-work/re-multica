DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM agent_runtime_pool_member WHERE approval_id IS NOT NULL) THEN
        RAISE EXCEPTION 'runtime order approval provenance must be retained during rollback';
    END IF;
END
$$;

ALTER TABLE agent_runtime_pool_member DROP COLUMN approval_id;
