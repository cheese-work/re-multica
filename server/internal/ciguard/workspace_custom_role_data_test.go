package ciguard

func init() {
	// Storage and workspace cleanup carry role data without deciding access.
	// Exempt only the exact SQL lines so authorization checks stay guarded.
	roleDataLines["server/migrations/990111_workspace_custom_role.up.sql"] = `CREATE TABLE IF NOT EXISTS workspace_custom_role (
ALTER TABLE member ADD COLUMN IF NOT EXISTS custom_role_id UUID;`
	roleDataLines["server/migrations/990111_workspace_custom_role.down.sql"] = `ALTER TABLE member DROP COLUMN IF EXISTS custom_role_id;
DROP TABLE IF EXISTS workspace_custom_role;`
	roleDataLines["server/pkg/db/queries/workspace_delete.sql"] += `
deleted_custom_roles AS (
DELETE FROM workspace_custom_role WHERE workspace_id = $1`
	roleDataLines["server/internal/testutil/workspaces.go"] += `
deleted_workspace_custom_role AS (DELETE FROM workspace_custom_role WHERE workspace_id IN (SELECT id FROM doomed)),`
}
