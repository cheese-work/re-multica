package migrations

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestWorkspaceCustomRoleMigration(t *testing.T) {
	up := readMigrationFile(t, "990115_workspace_custom_role.up.sql")
	down := readMigrationFile(t, "990115_workspace_custom_role.down.sql")
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("integration test requires Postgres at DATABASE_URL")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
		CREATE SCHEMA workspace_custom_role_migration_test;
		SET LOCAL search_path TO workspace_custom_role_migration_test;
		CREATE TABLE member (role TEXT PRIMARY KEY);
		INSERT INTO member (role) VALUES ('owner'), ('admin'), ('member'), ('guest');
	`)
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if _, err := tx.Exec(ctx, up); err != nil {
			t.Fatalf("apply up migration: %v", err)
		}
	}

	var preserved int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM member
		WHERE role IN ('owner', 'admin', 'member', 'guest') AND custom_role_id IS NULL
	`).Scan(&preserved); err != nil || preserved != 4 {
		t.Fatalf("legacy roles with no custom role = %d, want 4, error = %v", preserved, err)
	}

	var id string
	var capabilities []string
	err = tx.QueryRow(ctx, `
		INSERT INTO workspace_custom_role (workspace_id, name)
		VALUES ('00000000-0000-4000-8000-000000000001', 'Viewer')
		RETURNING id::text, capabilities
	`).Scan(&id, &capabilities)
	if err != nil || id == "" || capabilities == nil || len(capabilities) != 0 {
		t.Fatalf("new role id = %q, capabilities = %v, error = %v", id, capabilities, err)
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO workspace_custom_role (workspace_id, name, capabilities) VALUES
			('00000000-0000-4000-8000-000000000001', 'Viewer', ARRAY['issue.read']),
			('00000000-0000-4000-8000-000000000002', 'Viewer', ARRAY['issue.read'])
		ON CONFLICT (workspace_id, name) DO NOTHING
	`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("insert same role name across workspaces: %v, error = %v", tag, err)
	}

	var storedRoleID string
	err = tx.QueryRow(ctx, `
		UPDATE member SET custom_role_id = $1::uuid WHERE role = 'guest'
		RETURNING custom_role_id::text
	`, id).Scan(&storedRoleID)
	if err != nil || storedRoleID != id {
		t.Fatalf("member custom role id = %q, want %q, error = %v", storedRoleID, id, err)
	}

	for range 2 {
		if _, err := tx.Exec(ctx, down); err != nil {
			t.Fatalf("apply down migration: %v", err)
		}
	}
	var removed bool
	if err := tx.QueryRow(ctx, `
		SELECT to_regclass('workspace_custom_role') IS NULL
		AND NOT EXISTS (
			SELECT 1 FROM pg_attribute
			WHERE attrelid = 'member'::regclass AND attname = 'custom_role_id' AND NOT attisdropped
		)
	`).Scan(&removed); err != nil || !removed {
		t.Fatalf("custom role storage removed = %t, error = %v", removed, err)
	}
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM member").Scan(&preserved); err != nil || preserved != 4 {
		t.Fatalf("legacy roles after rollback = %d, want 4, error = %v", preserved, err)
	}
}
