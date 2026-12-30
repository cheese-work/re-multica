-- old-version-safe: c2da1041 keeps writing the existing tables because the AFTER triggers only flag rows in the standalone managed_github_grant table. After an image rollback, c2da1041 cannot revoke grants issued by the newer server when access is lost. Those grants expire within one hour of issuance.
CREATE FUNCTION mark_managed_github_grants_for_revocation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME = 'project_member' THEN
        UPDATE managed_github_grant SET pending_revoke = true
        WHERE workspace_id = OLD.workspace_id AND project_id = OLD.project_id
          AND OLD.user_id = ANY(principals) AND NOT pending_revoke
          AND EXISTS (SELECT 1 FROM project WHERE id = OLD.project_id AND visibility = 'private');
    ELSIF TG_TABLE_NAME = 'project' THEN
        UPDATE managed_github_grant SET pending_revoke = true
        WHERE workspace_id = OLD.workspace_id AND project_id = OLD.id AND NOT pending_revoke;
    ELSIF TG_TABLE_NAME = 'agent_runtime' THEN
        UPDATE managed_github_grant SET pending_revoke = true
        WHERE workspace_id = OLD.workspace_id AND runtime_id = OLD.id AND NOT pending_revoke;
    ELSIF TG_TABLE_NAME = 'agent' THEN
        UPDATE managed_github_grant SET pending_revoke = true
        WHERE workspace_id = OLD.workspace_id AND agent_id = OLD.id AND NOT pending_revoke;
    END IF;
    RETURN NULL;
END
$$;

CREATE FUNCTION mark_removed_members_managed_github_grants() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE managed_github_grant SET pending_revoke = true
    WHERE workspace_id = OLD.workspace_id AND OLD.user_id = ANY(principals)
      AND NOT pending_revoke;
    RETURN NULL;
END
$$;

CREATE TRIGGER managed_github_grant_member_removed AFTER DELETE ON member
FOR EACH ROW EXECUTE FUNCTION mark_removed_members_managed_github_grants();
CREATE TRIGGER managed_github_grant_project_member_removed AFTER DELETE ON project_member
FOR EACH ROW EXECUTE FUNCTION mark_managed_github_grants_for_revocation();
CREATE TRIGGER managed_github_grant_project_private AFTER UPDATE OF visibility ON project
FOR EACH ROW WHEN (OLD.visibility IS DISTINCT FROM NEW.visibility AND NEW.visibility = 'private')
EXECUTE FUNCTION mark_managed_github_grants_for_revocation();
CREATE TRIGGER managed_github_grant_project_deleted AFTER DELETE ON project
FOR EACH ROW EXECUTE FUNCTION mark_managed_github_grants_for_revocation();
CREATE TRIGGER managed_github_grant_runtime_changed AFTER UPDATE OF owner_id, visibility, shared_with ON agent_runtime
FOR EACH ROW WHEN (OLD.owner_id IS DISTINCT FROM NEW.owner_id OR OLD.visibility IS DISTINCT FROM NEW.visibility
    OR OLD.shared_with IS DISTINCT FROM NEW.shared_with)
EXECUTE FUNCTION mark_managed_github_grants_for_revocation();
CREATE TRIGGER managed_github_grant_runtime_deleted AFTER DELETE ON agent_runtime
FOR EACH ROW EXECUTE FUNCTION mark_managed_github_grants_for_revocation();
CREATE TRIGGER managed_github_grant_agent_changed AFTER UPDATE OF owner_id, archived_at, permission_mode ON agent
FOR EACH ROW WHEN (OLD.owner_id IS DISTINCT FROM NEW.owner_id OR OLD.archived_at IS DISTINCT FROM NEW.archived_at
    OR OLD.permission_mode IS DISTINCT FROM NEW.permission_mode)
EXECUTE FUNCTION mark_managed_github_grants_for_revocation();
CREATE TRIGGER managed_github_grant_agent_deleted AFTER DELETE ON agent
FOR EACH ROW EXECUTE FUNCTION mark_managed_github_grants_for_revocation();
