-- old-version-safe: Adds a nullable column unused by previous binaries.
ALTER TABLE agent_task_queue ADD COLUMN tool_output_counts jsonb;
