-- Outcomes and stops are Eco's quality history: refuse while any exists.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM agent_task_run_preset_outcome) OR EXISTS (SELECT 1 FROM run_preset_eco_stop) THEN
        RAISE EXCEPTION 'cannot roll back run preset outcomes while outcomes or Eco stops exist';
    END IF;
END $$;

DROP TABLE IF EXISTS run_preset_eco_stop;
DROP TABLE IF EXISTS agent_task_run_preset_outcome;
