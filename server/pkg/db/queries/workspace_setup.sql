-- name: StageWorkspaceMetadata :one
-- Selected copies share the target workspace write fence.
WITH target AS (SELECT id FROM workspace WHERE id=sqlc.arg(target_id)::uuid FOR KEY SHARE),
labels AS (
 INSERT INTO issue_label(id,workspace_id,name,color,resource_type)
 SELECT sqlc.arg(id)::uuid,target.id,sqlc.arg(name)::text,s.color,s.resource_type
 FROM issue_label s,target WHERE s.id=sqlc.arg(source_id)::uuid AND sqlc.arg(kind)::text='label'
 RETURNING id
), projects AS (
 INSERT INTO project(id,workspace_id,title,visibility)
 SELECT sqlc.arg(id)::uuid,target.id,sqlc.arg(name)::text,s.visibility
 FROM project s,target WHERE s.id=sqlc.arg(source_id)::uuid AND sqlc.arg(kind)::text='project'
 RETURNING id,workspace_id,visibility
), owners AS (
 INSERT INTO project_member(workspace_id,project_id,user_id,added_by)
 SELECT p.workspace_id,p.id,m.user_id,m.user_id FROM projects p
 JOIN member m ON m.workspace_id=p.workspace_id AND m.role='owner'
 WHERE p.visibility='private'
)
SELECT (SELECT count(*) FROM labels)+(SELECT count(*) FROM projects) AS copied;
