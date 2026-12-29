DROP FUNCTION pilot_route_allows(record, record, boolean);
DROP TRIGGER stamp_pilot_runtime_pin ON agent_task_queue;
DROP FUNCTION stamp_pilot_runtime_pin();
ALTER TABLE agent_task_queue
    DROP COLUMN pilot_model,
    DROP COLUMN pilot_generation,
    DROP COLUMN pilot_runtime_id;
DROP TABLE pilot_runtime_pin;
