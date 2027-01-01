-- old-version-safe: Existing writes specify their columns and the new permission defaults to false.
ALTER TABLE agent ADD COLUMN IF NOT EXISTS may_read_restricted_tool_details BOOLEAN NOT NULL DEFAULT false;
