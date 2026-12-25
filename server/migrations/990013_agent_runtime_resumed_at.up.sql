-- When a paused runtime was last resumed. Work waiting for a machine that is
-- still off gets a full reconnect grace from this moment. NULL means never, so
-- every existing row keeps its behavior. Catalog-only.
ALTER TABLE agent_runtime ADD COLUMN IF NOT EXISTS resumed_at TIMESTAMPTZ;
