package ciguard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// Track role-bearing source lines, including declarations and split expressions,
// so aliases and multiline comparisons cannot silently extend the old policy.
var roleSource = regexp.MustCompile(`(?i)\b\w*role\w*\b|IsWorkspaceAdmin|["'](?:owner|admin|member|guest)["']`)
var literalRoleAttribute = regexp.MustCompile(`\brole\s*=\s*["']([a-zA-Z-]+)["']`)

// Strip only provenance comparisons so membership on the same line stays guarded.
var memberActorComparison = regexp.MustCompile(`(?i)\b\w*(?:actor_?type|author_?type|recipient_?type)\s*(?:===?|!==?|=|<>)\s*["']member["']|["']member["']\s*(?:===?|!==?|=|<>)\s*(?:\w+\.)*\w*(?:actor_?type|author_?type|recipient_?type)\b`)

var capabilitySubject = regexp.MustCompile(`\bcapability\.Can\(\s*(?:\w+\.)*\w*[Rr]ole\w*\s*,`)

func roleLines(data string) map[string]int {
	out := map[string]int{}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		// JSX accessibility roles are unrelated to workspace authorization.
		// Remove only literal attributes; expressions still get scanned.
		line = literalRoleAttribute.ReplaceAllStringFunc(line, func(attribute string) string {
			value := literalRoleAttribute.FindStringSubmatch(attribute)[1]
			if value == "owner" || value == "admin" || value == "member" || value == "guest" {
				return attribute
			}
			return ""
		})
		// The push query returns only the membership value. Its consumer uses capability.Can.
		if line == "m.role AS membership" {
			continue
		}
		original := line
		line = memberActorComparison.ReplaceAllString(line, "")
		line = capabilitySubject.ReplaceAllString(line, "capability.Can(")
		if strings.HasPrefix(line, "//") || strings.HasPrefix(line, "--") || strings.HasPrefix(line, "*") || !roleSource.MatchString(line) {
			continue
		}
		sum := sha256.Sum256([]byte(strings.Join(strings.Fields(original), " ")))
		out[hex.EncodeToString(sum[:])]++
	}
	return out
}

// Baseline maintenance after merging current main:
//  1. Review the source diff for every reported path, including deleted lines.
//  2. Remove only deleted fingerprints/counts from role_baseline.json. Never
//     regenerate the entire file or accept a new role check to make CI green.
//  3. Bind moved checks to their new source in capability/server_checks_test.json,
//     including a migration-backed function; preserve actor/resource invariants.
//  4. New permission decisions use capability.Can on the server (clients mirror
//     server decisions). Run both packages before pushing, then role-guard CI.
func TestRoleBaseline(t *testing.T) {
	raw, err := os.ReadFile("role_baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	baseline := map[string]map[string]int{}
	if err := json.Unmarshal(raw, &baseline); err != nil {
		t.Fatal(err)
	}
	// Historical migrations are frozen separately; the live-source baseline only shrinks.
	raw, err = os.ReadFile("role_migrations_test.json")
	if err != nil {
		t.Fatal(err)
	}
	var migrations map[string]map[string]int
	if err := json.Unmarshal(raw, &migrations); err != nil {
		t.Fatal(err)
	}
	for path, lines := range migrations {
		if !strings.HasPrefix(path, "server/migrations/") || baseline[path] != nil {
			t.Fatalf("invalid historical migration path %s", path)
		}
		baseline[path] = lines
	}
	root := filepath.Clean("../../..")
	actual := roleSources(t, root)
	for path, lines := range actual {
		for hash, count := range lines {
			if count > baseline[path][hash] {
				t.Errorf("new role-dependent source in %s (%s); review the diff and use server capability.Can; clients mirror server decisions. See TestRoleBaseline maintenance steps", path, hash)
			}
		}
	}
	// Deleted checks must be removed from the baseline; it only shrinks.
	for path, lines := range baseline {
		for hash, count := range lines {
			if count > actual[path][hash] {
				t.Errorf("shrink stale role baseline in %s (%s): remove only deleted fingerprints/counts from role_baseline.json; map moved checks in capability/server_checks_test.json; run go test -count=1 ./internal/capability ./internal/ciguard from server. See TestRoleBaseline maintenance steps", path, hash)
			}
		}
	}
}

// These exact lines carry role data without deciding access. Squad roster
// labels are free text. The realtime membership query projects the role
// for the capability check in Go.
var roleDataLines = map[string]string{
	"server/internal/middleware/workspace.go":         "message = cappedRoleMessage(member.Role, capability.BuiltInGrantees(*action, access))",
	"server/internal/modelconnection/proxy.go":        anthropicMessageField,
	"server/pkg/db/queries/member.sql":                "SELECT m.user_id, m.workspace_id, m.role",
	"server/internal/handler/workspace_setup_plan.go": "COALESCE(sm.role,'') FROM (",
	"server/pkg/db/queries/workspace_setup.sql": `INSERT INTO squad_member(squad_id,member_type,member_id,role)
SELECT squads.id,'agent',(sqlc.arg(agent_map)::jsonb->>sm.member_id::text)::uuid,sm.role`,
}

// Anthropic's message field is input to protocol validation, independent of workspace authorization.
const anthropicMessageField = `"messages": {"role", "content"},`

// Exact job-role directory declarations and data operations. The SQL role
// predicates select job-role recipients. Route access still goes through
// the workspace capability and human-actor middleware.
var jobRoleDataLines = map[string]string{
	"server/cmd/multica/cmd_role.go": `func newRoleCommand() *cobra.Command {
root := &cobra.Command{Use: "role", Short: "Look up or edit workspace job roles (JSON output)"}
&cobra.Command{Use: "list", Short: "List job roles and their holders", Args: cobra.NoArgs, RunE: runRole},
&cobra.Command{Use: "resolve <key> <ask|notify|handover|approve>", Short: "Resolve recipients for an action", Args: cobra.ExactArgs(2), RunE: runRole},
&cobra.Command{Use: "set <key> <file>", Short: "Save a role from JSON with name, holder_ids and optional backup_id", Args: cobra.ExactArgs(2), RunE: runRole},
func runRole(cmd *cobra.Command, args []string) error {
path := "/api/workspaces/" + url.PathEscape(ws) + "/roles"`,
	"server/cmd/multica/main.go": `rootCmd.AddCommand(workspaceCmd, newRoleCommand())`,
	"server/cmd/server/router.go": `r.Get("/roles", h.ReadJobRoles)
r.Get("/roles/{roleKey}", h.ReadJobRoles)
r.With(handler.RequireHumanActor).Put("/roles/{roleKey}", h.PutJobRole)`,
	"server/internal/featureflags/keys.go": `JobRoleDirectory = "job_role_directory"`,
	"server/internal/handler/daemon.go": `if h.FeatureFlags.IsEnabled(r.Context(), featureflags.JobRoleDirectory, false) {
resp.WorkspaceContext += h.jobRoleContext(r.Context(), ws.ID)`,
	"server/internal/handler/job_roles.go": `var jobRoleKey = regexp.MustCompile(` + "`" + `^[a-z][a-z0-9-]{0,63}$` + "`" + `)
type jobRoleHolder struct {
func (h *Handler) ReadJobRoles(w http.ResponseWriter, r *http.Request) {
key := chi.URLParam(r, "roleKey")
if key != "" && !roleAllowed(action, "ask", "notify", "handover", "approve") {
roles, err := h.Queries.ListJobRoles(ctx, db.ListJobRolesParams{WorkspaceID: member.WorkspaceID, Key: key})
writeError(w, http.StatusInternalServerError, "failed to read job roles")
directory := make([]map[string]any, 0, len(roles))
for _, role := range roles {
directory = append(directory, map[string]any{"id": role.ID, "key": role.Key, "name": role.Name, "holders": json.RawMessage(role.Holders)})
if len(roles) == 0 {
writeError(w, http.StatusNotFound, "job role not found")
var holders []jobRoleHolder
if err := json.Unmarshal(roles[0].Holders, &holders); err != nil {
writeError(w, http.StatusInternalServerError, "failed to read job role holders")
writeError(w, http.StatusConflict, "no job role holder or backup can be resolved for approval")
owner, err := h.Queries.JobRoleFallbackOwner(ctx, member.WorkspaceID)
writeError(w, http.StatusConflict, "job role is empty and no workspace owner could be resolved")
holders, via = []jobRoleHolder{{MemberID: owner.MemberID, UserID: owner.UserID, Name: owner.Name}}, "owner"
func (h *Handler) PutJobRole(w http.ResponseWriter, r *http.Request) {
key := chi.URLParam(r, "roleKey")
if json.NewDecoder(r.Body).Decode(&req) != nil || !jobRoleKey.MatchString(key) || strings.TrimSpace(req.Name) == "" || len(req.Name) > 128 {
writeError(w, http.StatusBadRequest, "a valid job role key and name are required")
id, status := h.saveJobRole(ctx, member.WorkspaceID, key, strings.TrimSpace(req.Name), req.HolderIDs, req.BackupID)
writeError(w, status, "failed to save job role")
func (h *Handler) saveJobRole(ctx context.Context, ws pgtype.UUID, key, name string, ids []pgtype.UUID, backup pgtype.UUID) (pgtype.UUID, int) {
if err := q.LockJobRoles(ctx, ws); err != nil {
id, err := q.PutJobRole(ctx, db.PutJobRoleParams{WorkspaceID: ws, Key: key, Name: name})
count, err := q.InsertJobRoleHolders(ctx, db.InsertJobRoleHoldersParams{RoleID: id, WorkspaceID: ws, MemberIds: ids, BackupID: backup})
func (h *Handler) jobRoleContext(ctx context.Context, workspaceID pgtype.UUID) string {
roles, err := h.Queries.ListJobRoles(ctx, db.ListJobRolesParams{WorkspaceID: workspaceID})
if err != nil || len(roles) == 0 {
directory.WriteString("\n\nJob role directory:")
for _, role := range roles {
fmt.Fprintf(&directory, "\n- %q (%s)", role.Name, role.Key)
var holders []jobRoleHolder
if json.Unmarshal(role.Holders, &holders) == nil {`,
	"server/internal/handler/workspace.go": `w.Header()["X-Empty-Job-Roles"] = result.EmptyJobRoles
w.Header()["X-Empty-Job-Roles"] = result.EmptyJobRoles`,
	"server/internal/handler/workspace_revoke.go": `if err := qtx.LockJobRoles(ctx, workspaceID); err != nil {
result.EmptyJobRoles, err = qtx.RemoveMemberFromJobRoles(ctx, db.RemoveMemberFromJobRolesParams{WorkspaceID: workspaceID, MemberID: memberID})
EmptyJobRoles      []string`,
	"server/internal/testutil/workspaces.go": `deleted_job_role_holder AS (DELETE FROM job_role_holder WHERE role_id IN (
SELECT id FROM job_role WHERE workspace_id IN (SELECT id FROM doomed)
deleted_job_role AS (DELETE FROM job_role WHERE workspace_id IN (SELECT id FROM doomed)),`,
	"server/migrations/990062_job_roles.down.sql": `DROP TABLE job_role_holder;
DROP TABLE job_role;`,
	"server/migrations/990062_job_roles.up.sql": `CREATE TABLE job_role (
CREATE TABLE job_role_holder (
role_id uuid NOT NULL,
PRIMARY KEY (role_id, member_id),
UNIQUE (role_id, position)`,
	"server/pkg/db/queries/job_roles.sql": `SELECT pg_advisory_xact_lock(hashtextextended('job-role/' || sqlc.arg(workspace_id)::uuid::text, 0));
FROM job_role_holder h JOIN member m ON m.id = h.member_id
WHERE h.role_id = r.id AND m.workspace_id = r.workspace_id
AND m.role IN ('owner', 'admin', 'member')
FROM job_role r
WHERE m.workspace_id = $1 AND m.role = 'owner' ORDER BY m.created_at, m.id LIMIT 1;
INSERT INTO job_role (workspace_id, key, name)
DELETE FROM job_role_holder WHERE role_id IN (SELECT id FROM saved)
INSERT INTO job_role_holder (role_id, member_id, position, source)
SELECT sqlc.arg(role_id), m.id, CASE WHEN m.id = sqlc.narg(backup_id)::uuid THEN 0 ELSE requested.position END, 'manual'
WHERE m.workspace_id = sqlc.arg(workspace_id) AND m.role IN ('owner', 'admin', 'member')
DELETE FROM job_role_holder h USING job_role r
WHERE r.workspace_id = sqlc.arg(workspace_id) AND h.role_id = r.id
RETURNING h.role_id
SELECT r.key FROM removed JOIN job_role r ON r.id = removed.role_id
WHERE NOT EXISTS (SELECT 1 FROM job_role_holder h
WHERE h.role_id = removed.role_id AND h.member_id <> sqlc.arg(member_id))`,
	"server/pkg/db/queries/workspace_delete.sql": `deleted_job_role_holders AS (
DELETE FROM job_role_holder WHERE role_id IN (SELECT id FROM job_role WHERE workspace_id = $1)
deleted_job_roles AS (
DELETE FROM job_role WHERE workspace_id = $1`,
}

func rolePolicyLines(path, data string) map[string]int {
	lines := roleLines(data)
	for hash, count := range roleLines(roleDataLines[path] + "\n" + jobRoleDataLines[path]) {
		if lines[hash] <= count {
			delete(lines, hash)
		} else {
			lines[hash] -= count
		}
	}
	return lines
}

func roleSources(t *testing.T, root string) map[string]map[string]int {
	t.Helper()
	actual := map[string]map[string]int{}
	for _, dir := range []string{"server", "packages", "apps/web", "apps/desktop", "apps/mobile"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path == filepath.Join(root, "server/internal/capability") {
					return filepath.SkipDir
				}
				switch d.Name() {
				case "node_modules", ".next", "generated":
					return filepath.SkipDir
				}
				return nil
			}
			ext := filepath.Ext(path)
			if ext != ".go" && ext != ".sql" && ext != ".ts" && ext != ".tsx" {
				return nil
			}
			for _, suffix := range []string{"_test.", ".test.", ".spec."} {
				if strings.Contains(d.Name(), suffix) {
					return nil
				}
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if lines := rolePolicyLines(rel, string(data)); len(lines) > 0 {
				actual[rel] = lines
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return actual
}

func TestRoleScannerRoleDataLines(t *testing.T) {
	for path, data := range roleDataLines {
		if len(rolePolicyLines(path, data)) != 0 {
			t.Errorf("role data flagged in %s", path)
		}
		if len(rolePolicyLines("server/pkg/db/queries/other.sql", data)) == 0 {
			t.Errorf("role data exception leaked outside %s", path)
		}
		policy := "WHERE m.role = 'admin'"
		if !reflect.DeepEqual(rolePolicyLines(path, data+"\n"+policy), roleLines(policy)) {
			t.Errorf("role data hid a role decision in %s", path)
		}
	}
}

func TestAnthropicMessageFieldDoesNotMaskMembership(t *testing.T) {
	path := "server/internal/modelconnection/proxy.go"
	policy := `if m.Role == "admin" {}`
	if !reflect.DeepEqual(rolePolicyLines(path, anthropicMessageField+"\n"+policy), roleLines(policy)) {
		t.Fatal("Anthropic field exception masked a membership decision")
	}
	if len(rolePolicyLines("server/internal/modelconnection/other.go", anthropicMessageField)) != 1 {
		t.Fatal("Anthropic field exception leaked to another file")
	}
}

func TestRoleMigrationSources(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"server/migrations", "packages", "apps/web", "apps/desktop", "apps/mobile"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	path := "server/migrations/999999_policy.up.sql"
	for _, source := range []string{"SELECT role = 'admin' FROM member;", "CREATE OR REPLACE FUNCTION policy() RETURNS bool LANGUAGE sql AS $$ SELECT role IN ('owner', 'admin') FROM member $$;"} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(roleSources(t, root)[path], roleLines(source)) {
			t.Fatal("migration role decision not scanned")
		}
	}
}

func TestRoleScanner(t *testing.T) {
	if len(roleLines(`capability.Can(member.Role, capability.AgentManageAny, resource)`)) != 0 {
		t.Fatal("central decision treated as legacy role policy")
	}
	if len(roleLines(`capability.Can(member.Role, capability.AgentManageAny, resource) || member.Role == "guest"`)) == 0 {
		t.Fatal("central decision hid a legacy comparison")
	}

	for _, source := range []string{`if task.TriggerAuthorType == "member" {}`, `WHERE c.author_type = 'member'`, `if "member" != event.ActorType {}`, `if (event.actor_type === "member") {}`} {
		if len(roleLines(source)) != 0 {
			t.Errorf("actor kind treated as membership: %s", source)
		}
	}
	for _, source := range []string{`if actorType == "member" && myRole == "guest" {}`, `WHERE author_type = 'member' AND role = 'admin'`} {
		if len(roleLines(source)) == 0 {
			t.Errorf("actor filtering hid membership: %s", source)
		}
	}
	for _, source := range []string{`if memberRole == "member" {}`, `if (myRole === "member") {}`} {
		if len(roleLines(source)) == 0 {
			t.Errorf("missed aliased membership comparison: %s", source)
		}
	}
	for _, source := range []string{`<span role="status" />`, `role="button"`, `<div role='dialog'>`} {
		if len(roleLines(source)) != 0 {
			t.Errorf("ARIA attribute treated as workspace policy: %s", source)
		}
	}
	if len(roleLines(`<span role="status" hidden={myRole === "member"} />`)) == 0 {
		t.Fatal("ARIA filtering hid a membership expression")
	}
	for _, source := range []string{`if m.Role == "admin" {}`, "if (viewer.role\n === 'guest') {}", `roleAllowed(role, "owner", "admin")`, `WHERE m.role IN ('owner', 'admin')`, `case "owner":`} {
		if len(roleLines(source)) == 0 {
			t.Errorf("missed %s", source)
		}
	}
	if !reflect.DeepEqual(roleLines(`const name = "sample"`), map[string]int{}) {
		t.Fatal("unrelated source matched")
	}
	counts := roleLines("if m.Role == x {}\nif m.Role == x {}")
	for _, count := range counts {
		if count != 2 {
			t.Fatal("duplicate comparison not counted")
		}
	}
	if len(counts) != 1 {
		t.Fatal("comparison fingerprint changed")
	}
}

func TestRoleGuardWorkflowCoversClients(t *testing.T) {
	data, err := os.ReadFile("../../../.github/workflows/role-guard.yml")
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(data)
	// A client-only PR must run this scan independently of backend selection.
	for _, required := range []string{"  pull_request:", "  merge_group:", "working-directory: server/internal/ciguard", "run: go test -count=1 role_baseline_test.go"} {
		if !strings.Contains(workflow, required) {
			t.Errorf("missing workflow contract %q", required)
		}
	}
	if regexp.MustCompile(`(?m)^\s*(?:paths(?:-ignore)?|if|needs):`).MatchString(workflow) {
		t.Fatal("cross-surface guard must not depend on path or backend job selection")
	}
}

func TestRoleScannerCapabilityAndRecipientBoundaries(t *testing.T) {
	for _, source := range []string{`if capability.Can(m.Role, capability.DocRead, resource) {}`, `WHERE i.recipient_type = 'member'`} {
		if len(roleLines(source)) != 0 {
			t.Errorf("capability/provenance treated as a raw role check: %s", source)
		}
	}
	for _, source := range []string{`if capability.Can(m.Role, capability.DocRead, resource) && m.Role == "guest" {}`, `WHERE i.recipient_type = 'member' AND m.role = 'admin'`, `if other.Can(m.Role, action, resource) {}`} {
		if len(roleLines(source)) == 0 {
			t.Errorf("raw role check escaped: %s", source)
		}
	}
}
