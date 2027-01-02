-- name: CreateOwnerDecision :exec
INSERT INTO owner_decision (workspace_id, issue_id, project_id, answer_id, owner_id, gate, scope, question_identity, created_at, expires_at)
VALUES (@workspace_id, @issue_id, @project_id, @answer_id, @owner_id, @gate, @scope::jsonb, @question_identity, @created_at, @expires_at)
ON CONFLICT (workspace_id, answer_id) DO NOTHING;

-- name: RevokeOwnerDecision :execrows
UPDATE owner_decision SET revoked_at = COALESCE(revoked_at, now())
WHERE workspace_id = @workspace_id AND answer_id = @answer_id AND owner_id = @owner_id;

-- name: ListOwnerDecisionCandidates :many
-- Select the newest record before filtering expired, revoked or deleted
-- answers so these records prevent reuse of the older decision.
WITH newest AS (
    SELECT DISTINCT ON (d.question_identity) d.*
    FROM owner_decision d
    LEFT JOIN issue i ON i.id = d.issue_id AND i.workspace_id = d.workspace_id
    WHERE d.workspace_id = @workspace_id AND COALESCE(d.project_id, i.project_id) = @project_id
      AND d.owner_id = @owner_id AND d.gate = @gate AND d.scope = @scope::jsonb
      AND (@scope::jsonb = 'null'::jsonb OR d.question_identity = @question_identity)
    ORDER BY d.question_identity, d.created_at DESC, d.answer_id DESC
)
SELECT newest.answer_id, count(*) OVER () AS candidate_count
FROM newest
JOIN issue i ON i.id = newest.issue_id AND i.workspace_id = newest.workspace_id
  AND i.project_id = @project_id
JOIN comment c ON c.id = newest.answer_id AND c.workspace_id = newest.workspace_id
  AND c.issue_id = newest.issue_id
JOIN comment question ON question.id = c.parent_id AND question.issue_id = c.issue_id
  AND question.workspace_id = c.workspace_id AND question.question_answer_comment_id = c.id
LEFT JOIN confirmed_answer ca ON ca.workspace_id = newest.workspace_id AND ca.source_comment_id = newest.answer_id
WHERE newest.revoked_at IS NULL AND newest.expires_at > now()
  AND c.deleted_at IS NULL AND question.deleted_at IS NULL AND c.actor_source = 'session'
  AND c.question_answer->'decision_expires_at' IS NOT NULL AND ca.revoked_at IS NULL
ORDER BY newest.created_at DESC, newest.answer_id DESC
LIMIT 10;

-- name: ListOwnerQuestionReplayCandidates :many
-- Preserve newest-first ordering even for an answer that can no longer block.
-- The handler selects the first matching decision before checking eligibility.
SELECT card.question, COALESCE(
    card.deleted_at IS NULL AND answer.id IS NOT NULL AND answer.deleted_at IS NULL
    AND answer.author_type = 'member' AND answer.actor_source = 'session'
    AND answer.question_answer->'answers'->0 IS NOT NULL
    AND lower(btrim(answer.question_answer->>'note')) IN ('shiftleft: đừng hỏi lại', 'đừng hỏi lại', 'do not ask again')
    AND decision.revoked_at IS NULL AND (decision.expires_at IS NULL OR decision.expires_at > now())
    AND confirmed.revoked_at IS NULL, false
)::boolean AS can_block, answer.id AS answer_id, answer.author_id
FROM comment card
LEFT JOIN comment answer ON answer.id = card.question_answer_comment_id AND answer.parent_id = card.id
    AND answer.workspace_id = card.workspace_id AND answer.issue_id = card.issue_id
LEFT JOIN owner_decision decision ON decision.workspace_id = answer.workspace_id AND decision.answer_id = answer.id
LEFT JOIN confirmed_answer confirmed ON confirmed.workspace_id = answer.workspace_id AND confirmed.source_comment_id = answer.id
WHERE card.workspace_id = @workspace_id AND card.issue_id = @issue_id
  AND card.question_answered_at IS NOT NULL
  AND CASE WHEN sqlc.arg(match_references)::boolean THEN
      card.question->>'gate' = sqlc.arg(question_payload)::jsonb->>'gate'
      AND (card.question->>'decision_kind') IS NOT DISTINCT FROM (sqlc.arg(question_payload)::jsonb->>'decision_kind')
      AND (card.question->'scope') IS NOT DISTINCT FROM (sqlc.arg(question_payload)::jsonb->'scope')
      AND card.question->'ui_comparison' IS NULL
  ELSE (card.question - 'prior_status' - 'released_status' - 'review_candidate') =
      (sqlc.arg(question_payload)::jsonb - 'prior_status' - 'released_status' - 'review_candidate')
  END
ORDER BY card.question_answered_at DESC, card.id DESC;
