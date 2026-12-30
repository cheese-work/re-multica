-- name: HoldOutboundReview :execrows
-- Duplicate completions keep the existing card. A revision invalidates it.
UPDATE channel_task_delivery d
SET review_id = @review_id, review_digest = @digest::bytea, review_reason = @reason::text
FROM channel_installation i
WHERE d.task_id = @task_id AND i.id = d.installation_id AND i.workspace_id = @workspace_id
  AND i.status = 'active' AND d.approved_at IS NULL
  AND d.review_digest IS DISTINCT FROM @digest::bytea;

-- name: ConsumeOutboundReview :execrows
-- Claim before any provider I/O. A failed or ambiguous POST cannot reuse a claim.
UPDATE channel_task_delivery d
SET approved_by = @actor_id::uuid, approved_at = now()
FROM channel_installation i, channel_chat_session_binding b, member m, chat_message c
WHERE d.task_id = @task_id AND d.review_id = @review_id AND d.review_digest = @digest::bytea
  AND d.approved_at IS NULL AND i.id = d.installation_id AND i.workspace_id = @workspace_id
  AND i.status = 'active' AND b.id = d.binding_id AND b.retired_at IS NULL
  AND b.route_revision = d.route_revision AND b.installation_id = d.installation_id
  AND b.channel_chat_id = d.channel_chat_id AND b.channel_type = d.channel_type
  AND c.task_id = d.task_id AND c.role = 'assistant' AND c.id = @message_id
  AND c.chat_session_id = b.chat_session_id AND c.content = @content
  AND m.workspace_id = i.workspace_id AND m.user_id = @actor_id::uuid AND m.role = ANY(@roles::text[]);
