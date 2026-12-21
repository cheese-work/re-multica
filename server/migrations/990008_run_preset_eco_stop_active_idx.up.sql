CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS run_preset_eco_stop_active_idx ON run_preset_eco_stop (cohort) WHERE reset_at IS NULL;
