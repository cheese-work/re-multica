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

-- name: StageWorkspaceDraft :one
-- Only allowlisted fields cross the workspace boundary. The target write
-- fence covers the direct copies and their file and roster rows.
WITH target AS (SELECT id FROM workspace WHERE id=sqlc.arg(target_id)::uuid FOR KEY SHARE),
agents AS (
 INSERT INTO agent(id,workspace_id,name,description,avatar_url,instructions,model,runtime_mode,visibility,permission_mode)
 SELECT sqlc.arg(id)::uuid,target.id,sqlc.arg(name)::text,a.description,a.avatar_url,a.instructions,a.model,'local','private','private'
 FROM agent a,target WHERE a.id=sqlc.arg(source_id)::uuid AND a.workspace_id=sqlc.arg(source_workspace_id)::uuid
 AND a.archived_at IS NULL AND a.kind='user' AND sqlc.arg(kind)::text='agent'
 RETURNING id
), skills AS (
 INSERT INTO skill(id,workspace_id,name,description,content,visibility,created_by)
 SELECT sqlc.arg(id)::uuid,target.id,sqlc.arg(name)::text,s.description,s.content,s.visibility,sqlc.arg(requester)::uuid
 FROM skill s,target WHERE s.id=sqlc.arg(source_id)::uuid AND s.workspace_id=sqlc.arg(source_workspace_id)::uuid
 AND sqlc.arg(kind)::text='skill'
 RETURNING id
), files AS (
 INSERT INTO skill_file(skill_id,path,content)
 SELECT skills.id,f.path,f.content FROM skills CROSS JOIN skill_file f WHERE f.skill_id=sqlc.arg(source_id)::uuid
), squads AS (
 INSERT INTO squad(id,workspace_id,name,description,avatar_url,instructions,leader_id,creator_id)
 SELECT sqlc.arg(id)::uuid,target.id,sqlc.arg(name)::text,s.description,s.avatar_url,s.instructions,
 (sqlc.arg(agent_map)::jsonb->>s.leader_id::text)::uuid,sqlc.arg(requester)::uuid
 FROM squad s,target WHERE s.id=sqlc.arg(source_id)::uuid AND s.workspace_id=sqlc.arg(source_workspace_id)::uuid
 AND s.archived_at IS NULL AND sqlc.arg(kind)::text='squad' AND sqlc.arg(agent_map)::jsonb ? s.leader_id::text
 RETURNING id,leader_id
), roster AS (
 INSERT INTO squad_member(squad_id,member_type,member_id,role)
 SELECT squads.id,'agent',squads.leader_id,'' FROM squads
 WHERE NOT EXISTS (SELECT 1 FROM squad_member sm JOIN squad s ON s.id=sm.squad_id
                   WHERE s.id=sqlc.arg(source_id)::uuid AND sm.member_type='agent' AND sm.member_id=s.leader_id)
 UNION ALL
 SELECT squads.id,'agent',(sqlc.arg(agent_map)::jsonb->>sm.member_id::text)::uuid,sm.role
 FROM squads CROSS JOIN squad_member sm WHERE sm.squad_id=sqlc.arg(source_id)::uuid
 AND sm.member_type='agent' AND sqlc.arg(agent_map)::jsonb ? sm.member_id::text
)
SELECT (SELECT count(*) FROM agents)+(SELECT count(*) FROM skills)+(SELECT count(*) FROM squads) AS copied;
