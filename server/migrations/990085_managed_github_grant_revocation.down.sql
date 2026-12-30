DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM managed_github_grant WHERE sealed_token IS NOT NULL AND expires_at > now()) THEN
        RAISE EXCEPTION 'Wait for managed GitHub grants to expire or revoke them before rolling back';
    END IF;
END
$$;

DROP TRIGGER IF EXISTS managed_github_grant_agent_deleted ON agent;
DROP TRIGGER IF EXISTS managed_github_grant_agent_changed ON agent;
DROP TRIGGER IF EXISTS managed_github_grant_runtime_deleted ON agent_runtime;
DROP TRIGGER IF EXISTS managed_github_grant_runtime_changed ON agent_runtime;
DROP TRIGGER IF EXISTS managed_github_grant_project_deleted ON project;
DROP TRIGGER IF EXISTS managed_github_grant_project_private ON project;
DROP TRIGGER IF EXISTS managed_github_grant_project_member_removed ON project_member;
DROP TRIGGER IF EXISTS managed_github_grant_member_removed ON member;
DROP FUNCTION IF EXISTS mark_managed_github_grants_for_revocation();
DROP FUNCTION IF EXISTS mark_removed_members_managed_github_grants();
