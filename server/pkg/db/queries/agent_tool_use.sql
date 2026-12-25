-- name: ListAgentToolUse :many
-- What the agent's last finished runs opened: one row per distinct skill or MCP
-- call, and at least one row per run, so the caller can count runs too. A run
-- whose log was cleared says nothing and is left out. Only the argument that
-- names a skill or a server leaves this query, never a whole input.
WITH recent AS (
    SELECT id FROM agent_task_queue
    WHERE agent_id = @agent_id AND started_at IS NOT NULL AND transcript_purged_at IS NULL
      AND status IN ('completed', 'failed', 'cancelled')
      -- Always true here; it lets the run history index serve this lookup.
      AND NOT (escalation_for_task_id IS NOT NULL AND started_at IS NULL
               AND status IN ('deferred', 'cancelled'))
    ORDER BY created_at DESC, id DESC
    LIMIT @run_limit
), calls AS (
    SELECT m.task_id, m.tool, m.input,
           lower(m.tool) = 'skill' AS is_skill,
           m.tool LIKE 'mcp\_\_%' AS is_mcp,
           -- Codex reports an MCP call as {server, arguments}.
           CASE WHEN jsonb_typeof(m.input) = 'object' THEN m.input - 'server' - 'arguments' = '{}'::jsonb END AS names_server,
           -- Other tools load a skill by reading its file.
           CASE WHEN lower(m.tool) NOT IN ('write', 'edit', 'multiedit')
                THEN COALESCE(m.input->>'command', m.input->>'cmd', m.input->>'file_path', m.input->>'filePath', m.input->>'path')
           END AS reads
    FROM recent r
    JOIN task_message m ON m.task_id = r.id AND m.type = 'tool_use'
)
SELECT DISTINCT r.id AS task_id,
    COALESCE(CASE WHEN c.is_skill THEN COALESCE(c.input->>'skill', c.input->>'name', c.input->>'command', c.input->>'id') END, '')::text AS skill,
    COALESCE(CASE WHEN c.is_mcp THEN split_part(c.tool, '__', 2) WHEN c.names_server THEN c.input->>'server' END, '')::text AS server,
    COALESCE(CASE WHEN c.reads LIKE '%/SKILL.md%' THEN left(c.reads, 4000) END, '')::text AS reads
FROM recent r
LEFT JOIN calls c ON c.task_id = r.id;
