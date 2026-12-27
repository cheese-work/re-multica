DROP FUNCTION IF EXISTS runtime_cache_alarm_streaks(uuid, timestamptz);
DROP FUNCTION IF EXISTS runtime_prompt_cache_held(uuid, uuid, timestamptz);
DROP FUNCTION IF EXISTS runtime_prompt_cache_low(uuid, timestamptz);
DROP FUNCTION IF EXISTS runtime_cache_samples(timestamptz, timestamptz, uuid);
