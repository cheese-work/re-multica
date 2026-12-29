-- old-version-safe: Every row accepted by the previous server's validated issue origin CHECK also satisfies the widened CHECK.
-- Separate validation keeps the scan outside migration 990072's ACCESS EXCLUSIVE lock.
ALTER TABLE issue VALIDATE CONSTRAINT issue_origin_type_check;
