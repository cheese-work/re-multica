package migrations

import (
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"os"
	"strings"
	"testing"
)

func TestDocProjectScopeAdditiveMigrationAndRollback(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	conn, err := pgx.Connect(t.Context(), os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	schema := "doc_project_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	exec := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE SCHEMA " + schema)
	defer conn.Exec(t.Context(), "DROP SCHEMA "+schema+" CASCADE")
	exec("SET search_path TO " + schema)
	exec(`CREATE TABLE doc(id uuid PRIMARY KEY, workspace_id uuid, visibility text, owner_id uuid);
 CREATE TABLE doc_folder(id uuid PRIMARY KEY, workspace_id uuid, visibility text);
 CREATE TABLE attachment(id uuid PRIMARY KEY, issue_id uuid, comment_id uuid, chat_session_id uuid, chat_message_id uuid, task_id uuid, source_context_id uuid);
 CREATE TABLE member(workspace_id uuid, user_id uuid, role text);
 CREATE TABLE project(id uuid, workspace_id uuid, visibility text);
 CREATE TABLE project_member(project_id uuid, workspace_id uuid, user_id uuid);
 INSERT INTO doc(id,workspace_id,visibility) VALUES ('00000000-0000-0000-0000-000000000001',NULL,'workspace'),('00000000-0000-0000-0000-000000000002',NULL,'private');`)
	names := []string{"990040_doc_project_scope", "990041_doc_project_idx", "990042_doc_folder_project_idx", "990043_doc_attachment", "990044_doc_attachment_idx", "990045_doc_inbox_reader"}
	for _, name := range names {
		applyMigrationFile(t, t.Context(), conn, name+".up.sql")
	}
	var unchanged int
	if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM doc WHERE project_id IS NULL AND visibility IN ('workspace','private')").Scan(&unchanged); err != nil || unchanged != 2 {
		t.Fatalf("existing scope changed: %d %v", unchanged, err)
	}
	var valid int
	if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1 AND c.relname IN ('doc_project_idx','doc_folder_project_idx','doc_attachment_idx') AND i.indisvalid AND i.indisready", schema).Scan(&valid); err != nil || valid != 3 {
		t.Fatalf("indexes: %d %v", valid, err)
	}
	if _, err := conn.Exec(t.Context(), `INSERT INTO attachment(id,doc_id,issue_id) VALUES ('00000000-0000-0000-0000-000000000003','00000000-0000-0000-0000-000000000001','00000000-0000-0000-0000-000000000004')`); err == nil {
		t.Fatal("conflicting attachment owners accepted")
	}
	exec("UPDATE doc SET visibility='project',project_id='00000000-0000-0000-0000-000000000005' WHERE visibility='workspace'")
	if _, err := conn.Exec(t.Context(), readMigrationFile(t, "990040_doc_project_scope.down.sql")); err == nil || !strings.Contains(err.Error(), "private before rollback") {
		t.Fatalf("unsafe rollback accepted: %v", err)
	}
	exec("UPDATE doc SET visibility='private',project_id=NULL WHERE visibility='project'")
	for i := len(names) - 1; i >= 0; i-- {
		applyMigrationFile(t, t.Context(), conn, names[i]+".down.sql")
	}
}
