-- old-version-safe: e2c7a9ee does not query this new view. After rollback its doc access check does not enforce project membership.
CREATE VIEW doc_inbox_reader AS
SELECT d.id AS doc_id, d.workspace_id, m.user_id FROM doc d JOIN member m ON m.workspace_id = d.workspace_id
WHERE d.visibility = 'workspace' OR (d.visibility = 'private' AND d.owner_id = m.user_id)
 OR (d.visibility = 'project' AND m.role <> 'guest' AND EXISTS (
   SELECT 1 FROM project p WHERE p.id = d.project_id AND p.workspace_id = d.workspace_id
     AND (p.visibility = 'workspace' OR (p.visibility = 'private' AND EXISTS (
       SELECT 1 FROM project_member pm WHERE pm.project_id = p.id AND pm.workspace_id = p.workspace_id AND pm.user_id = m.user_id)))));
