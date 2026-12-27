-- name: CreateQuestionRefusal :execrows
-- The issue lock fences deletion, just as it does for comments and preview proofs.
INSERT INTO question_refusal (id, workspace_id, issue_id, agent_id, task_id, question)
SELECT @id::uuid, issue.workspace_id, issue.id, @agent_id::uuid, sqlc.narg('task_id')::uuid, @question
FROM issue WHERE issue.id = @issue_id AND issue.workspace_id = @workspace_id
FOR KEY SHARE OF issue;

-- name: ListQuestionRefusals :many
SELECT * FROM question_refusal
WHERE workspace_id = @workspace_id AND issue_id = @issue_id AND id > @after_id::uuid
ORDER BY id LIMIT 100;
