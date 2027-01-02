package ciguard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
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
		if strings.Contains(line, "role") && strings.ContainsAny(line, "\"'") {
			line = literalRoleAttribute.ReplaceAllStringFunc(line, func(attribute string) string {
				value := literalRoleAttribute.FindStringSubmatch(attribute)[1]
				if value == "owner" || value == "admin" || value == "member" || value == "guest" {
					return attribute
				}
				return ""
			})
		}
		// The push query returns only the membership value. Its consumer uses capability.Can.
		if line == "m.role AS membership" {
			continue
		}
		original := line
		// Both forms of the provenance comparison require a quoted member
		// literal. The capability expression starts with this exact call.
		if strings.Contains(strings.ToLower(line), "member") && strings.ContainsAny(line, "\"'") {
			line = memberActorComparison.ReplaceAllString(line, "")
		}
		if strings.Contains(line, "capability.Can(") {
			line = capabilitySubject.ReplaceAllString(line, "capability.Can(")
		}
		if strings.HasPrefix(line, "//") || strings.HasPrefix(line, "--") || strings.HasPrefix(line, "*") || !hasRoleSource(line) {
			continue
		}
		sum := sha256.Sum256([]byte(strings.Join(strings.Fields(original), " ")))
		out[hex.EncodeToString(sum[:])]++
	}
	return out
}

// Each roleSource alternative contains one of these ASCII fragments.
// Use "gue" so the prefilter also accepts the Unicode fold of s in guest.
func hasRoleSource(line string) bool {
	lower := strings.ToLower(line)
	return (strings.Contains(lower, "role") ||
		strings.Contains(lower, "owner") || strings.Contains(lower, "admin") ||
		strings.Contains(lower, "member") || strings.Contains(lower, "gue")) &&
		roleSource.MatchString(line)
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
	// Capture metadata describes a synthetic viewer and grants no access.
	"server/internal/agentquestion/ui_comparison.go": "Role  string `json:\"role\"`" + "\n" +
		"switch c.Role {" + "\n" +
		"case \"owner\", \"admin\", \"member\", \"guest\":" + "\n" +
		"return errors.New(\"ui_comparison.role: give the workspace role shown in the draft\")" + "\n" +
		"return errors.New(\"ui_comparison.current_page: attach the capture from main with matching route, role and width, commit and controls\")",
	// These literals identify who authored an event or uploaded content.
	"server/internal/handler/github_install_grant.go": `h.publish(protocol.EventGitHubInstallationCreated, workspaceID, "member", userID, map[string]any{`,
	"server/internal/handler/account_suspension.go":   `h.publish(protocol.EventAccountSuspended, "", "member", userID, map[string]any{`,
	"server/pkg/db/queries/storage_cleanup.sql":       `UNION SELECT a.uploader_id FROM attachment a WHERE a.id = ANY(sqlc.arg(attachment_ids)::uuid[]) AND a.uploader_type = 'member'`,
	"server/pkg/db/queries/supplement.sql":            `'member', c.author_id, c.author_id`,
	"server/internal/handler/project_workbench.go":    `if row.Role == "assistant" {`,
	// An invite carries the assigned role as data. The handler checks the already
	// authorized actor's membership under its row lock before writing the link.
	"server/pkg/db/queries/share_link.sql": `INSERT INTO workspace_share_link (workspace_id, code, code_sealed, code_hash, created_by, role, expires_at, max_uses)
VALUES (@workspace_id, @code, @code_sealed, @code_hash, @created_by, @role, @expires_at, @max_uses)`,
	"server/internal/handler/share_link.go": `if _, err := lockMemberRole(r.Context(), qtx, requester.ID, requester.Role); err != nil {
if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, errMemberRoleChanged) {`,
	"server/internal/middleware/workspace.go":   "message = cappedRoleMessage(member.Role, capability.BuiltInGrantees(*action, access))",
	"server/internal/modelconnection/checks.go": "body := []byte(fmt.Sprintf(`{\"model\":%q,\"max_tokens\":1,\"messages\":[{\"role\":\"user\",\"content\":\"Hi\"}]}`, model))",
	"server/internal/modelconnection/proxy.go":  anthropicMessageField,
	// These rows project the kind of wait and its assignee. Digest visibility
	// still uses the recipient's capability and project access.
	"server/pkg/db/queries/stuck_work.sql": `WHERE role = ANY(sqlc.arg('workspace_grants')::text[])
SELECT i.*, CASE WHEN i.assignee_type = 'member' THEN i.assignee_id END AS member_assignee_id,
(COALESCE(i.assignee_type = 'member', false) OR i.status = 'cheese_decision') AS human_wait`,
	"server/pkg/db/queries/member.sql": `SELECT m.user_id, m.workspace_id, m.role
INSERT INTO member (workspace_id, user_id, role, join_source, join_source_id, invited_by)
SELECT target.id, sqlc.arg(user_id), sqlc.arg(role), sqlc.narg(join_source), sqlc.narg(join_source_id), sqlc.narg(invited_by) FROM target`,
	"server/internal/handler/workspace_setup_plan.go": "COALESCE(sm.role,'') FROM (",
	// Storage and workspace cleanup carry role data without deciding access.
	// Exempt only the exact SQL lines so authorization checks stay guarded.
	"server/migrations/990115_workspace_custom_role.up.sql": `CREATE TABLE IF NOT EXISTS workspace_custom_role (
ALTER TABLE member ADD COLUMN IF NOT EXISTS custom_role_id UUID;`,
	"server/migrations/990115_workspace_custom_role.down.sql": `ALTER TABLE member DROP COLUMN IF EXISTS custom_role_id;
DROP TABLE IF EXISTS workspace_custom_role;`,
	"server/pkg/db/queries/workspace_delete.sql": `deleted_custom_roles AS (
DELETE FROM workspace_custom_role WHERE workspace_id = $1`,
	"server/internal/testutil/workspaces.go": `deleted_workspace_custom_role AS (DELETE FROM workspace_custom_role WHERE workspace_id IN (SELECT id FROM doomed)),`,
	// The transcript target query returns membership data. These call sites
	// pass it into taskRunAccessForRole, whose decisions use capability.Can.
	"server/pkg/db/queries/task_message.sql": `SELECT jsonb_object_agg(m.user_id::text, m.role)
) END)::jsonb AS transcript_member_roles`,
	"server/internal/handler/daemon.go": `readers := taskTranscriptReaders(task.TranscriptMemberRoles)`,
	"server/internal/handler/agent.go": `taskRunAccessForRole(member.Role).projectRuns(resp)
if actsAsAgent(r, actorType) || alwaysRedact || !canViewAgentSecrets(agent, userID, member.Role) {`,
	"server/internal/handler/plugin_action.go": `access = taskRunAccessForRole(actor.Member.Role)`,
	"server/internal/handler/task_run_projection.go": `func taskRunAccessForRole(role string) taskRunAccess {
return taskRunAccessForRole(member.Role)
func taskTranscriptReaders(rawRoles []byte) map[string]bool {
var roles map[string]string
if len(rawRoles) == 0 {
if err := json.Unmarshal(rawRoles, &roles); err != nil {
slog.Warn("decode task transcript member roles", "error", err)
for userID, role := range roles {
access := taskRunAccessForRole(role)`,
	// Inbox queries apply capability.BuiltInGrantees to the current database
	// snapshot. The bound sets come from Go's policy, including after demotion.
	"server/pkg/db/queries/inbox.sql": `AND ($4 <> 'read_volume_alert' OR role = ANY(sqlc.narg('security_alert_grants')::text[]))
AND reader.role = ANY(sqlc.narg('security_reader_grants')::text[])
AND (i.type <> 'read_volume_alert' OR m.role = ANY(sqlc.narg('security_alert_grants')::text[]))
WHERE m.user_id = sqlc.arg(user_id) AND m.role = ANY(sqlc.arg(workspace_grants)::text[])
AND m.role = ANY(sqlc.arg(workspace_grants)::text[]) FOR KEY SHARE OF w);`,
	// This is the inbox recipient discriminator, which is separate from its grants.
	"server/internal/handler/inbox.go":                         `return "member"`,
	"server/migrations/990111_account_security_inbox.up.sql":   `CHECK ((recipient_type IN ('member', 'agent') AND type <> 'account_security') OR (recipient_type = 'account_security' AND type = 'account_security')) NOT VALID;`,
	"server/migrations/990111_account_security_inbox.down.sql": `ADD CONSTRAINT inbox_item_recipient_type_check CHECK (recipient_type IN ('member', 'agent')) NOT VALID;`,
	"server/cmd/server/read_volume_inbox.go":                   `RecipientType: "member",`,
	"server/internal/service/provider_refusal.go":              `RecipientType: "member",`,
	"server/pkg/db/queries/workspace_setup.sql": `INSERT INTO squad_member(squad_id,member_type,member_id,role)
SELECT squads.id,'agent',(sqlc.arg(agent_map)::jsonb->>sm.member_id::text)::uuid,sm.role`,
	// These projections format built-in permission facts and the server's reveal decision for display.
	"packages/core/types/agent.ts": `workspace_roles: string[];`,
	"packages/core/api/schemas.ts": `workspace_roles: z.array(z.string()),`,
	"packages/views/agents/components/tabs/env-tab.tsx": `const revealRule = access?.workspace_roles?.includes("admin")
<p>{access?.workspace_roles ? revealRule : t(($) => $.tab_body.env.reveal_history_unavailable)}</p>`,
	"packages/views/settings/components/members-tab.tsx": `import roleFacts from "../../locales/role-facts.generated.json";
owner: { label: t(($) => $.members.roles.owner.label), icon: Crown },
admin: { label: t(($) => $.members.roles.admin.label), icon: Shield },
member: { label: t(($) => $.members.roles.member.label), icon: User },
guest: { label: t(($) => $.members.roles.guest.label), icon: Eye },
const rc = useRoleLabels()[link.role];
const ownFacts = currentMember && roleFacts[currentMember.role];
function RolePermissions({ facts, showRestrictions = true }: { facts: (typeof roleFacts)[MemberRole]; showRestrictions?: boolean }) {
facts.open_any_agent_secrets ? t(($) => $.members.role_facts.open_any)
: facts.open_own_agent_secrets ? t(($) => $.members.role_facts.open_own)
: showRestrictions && t(($) => $.members.role_facts.open_none),
facts.edit_any_agent ? t(($) => $.members.role_facts.edit_any) : showRestrictions && t(($) => $.members.role_facts.edit_restricted),
facts.manage_members ? t(($) => $.members.role_facts.manage_members) : showRestrictions && t(($) => $.members.role_facts.no_manage_members),
facts.delete_any_project ? t(($) => $.members.role_facts.delete_any) : showRestrictions && t(($) => $.members.role_facts.delete_restricted),
<RolePermissions facts={roleFacts[role]} />
role: shareLinkRole,
{(Object.keys(roleConfig) as MemberRole[]).filter((role) =>
canManageWorkspace ? role !== "guest" || guestsEnabled : role === currentMember?.role,
).map((role) => (
<div key={role} className="text-body font-medium">
{roleConfig[role].label}
<RolePermissions facts={roleFacts[role]} showRestrictions={canManageWorkspace} />
<RolePermissions facts={roleFacts[role]} />
<RolePermissions facts={roleFacts[shareLinkRole]} />`,
	// These calls bind existing invocation policy to the same human actor
	// and transaction. agentinvoke.Allowed enforces AgentRun.
	"server/internal/handler/squad.go":     `if !canInvokeAgentWithQueries(r.Context(), q, agent, "member", uid, uid, workspaceID) {`,
	"server/internal/handler/autopilot.go": `if !canInvokeAgentWithQueries(r.Context(), qtx, leadAgent, "member", actorID, actorID, workspaceID) {`,
	// Publish and inbox fields use the member principal discriminator.
	"server/internal/handler/run_verification.go": `h.publish(protocol.EventDaemonRegister, uuidToString(rt.WorkspaceID), "member", uuidToString(user.ID), map[string]any{"action": "update"})
h.publish(protocol.EventInboxBatchArchived, uuidToString(member.WorkspaceID), "member", userID, map[string]any{`,
	"server/internal/handler/instruction_change.go": `h.publish(protocol.EventAgentStatus, uuidToString(updated.WorkspaceID), "member", uuidToString(change.UserID),`,
	"server/internal/service/run_verification.go":   `RecipientType: "member",`,
	"server/internal/service/instruction_change.go": `RecipientType: "member",
ActorType: "member",`,
	// Client renderers display principals and role data supplied by the API.
	"packages/views/run-verification/held-run.tsx": `: t(($) => $.held_runs.waiting_for, { name: getActorName("member", run.needs_verification_from) }),`,
	"server/cmd/multica/cmd_workspace.go": `headers := []string{"ID", "EMAIL", "ROLE", "STATUS", "INVITED BY", "EXPIRES AT"}
strVal(inv, "role"),`,
	"server/internal/handler/agent_env.go": "WorkspaceRoles []string        `json:\"workspace_roles\"`\n" + `WorkspaceRoles: capability.BuiltInGrantees(capability.AgentSecretsReadAny, capability.Resource{Visible: true, Listed: true}),
return canViewAgentSecrets(agent, uuidToString(member.UserID), member.Role)`,
}

// Anthropic's message field is input to protocol validation, independent of workspace authorization.
const anthropicMessageField = `"messages": {"role", "content"},`

// Exact job-role directory declarations and data operations. The SQL role
// predicates select job-role recipients. Route access still goes through
// the workspace capability and human-actor middleware.
var jobRoleDataLines = map[string]string{
	"server/cmd/multica/cmd_role.go": `func newRoleCommand() *cobra.Command {
root := &cobra.Command{Use: "role", GroupID: groupCore, Short: "Look up or edit workspace job roles (JSON output)"}
&cobra.Command{Use: "list", Short: "List job roles and their holders", Args: cobra.NoArgs, RunE: runRole},
&cobra.Command{Use: "resolve <key> <ask|notify|handover|approve>", Short: "Resolve recipients for an action", Args: cobra.ExactArgs(2), RunE: runRole},
&cobra.Command{Use: "set <key> <file>", Short: "Save a role from JSON with name, holder_ids and optional backup_id", Args: cobra.ExactArgs(2), RunE: runRole},
func runRole(cmd *cobra.Command, args []string) error {
path := "/api/workspaces/" + url.PathEscape(ws) + "/roles"`,
	"server/cmd/multica/main.go": `rootCmd.AddCommand(newRoleCommand())`,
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
	"server/migrations/990128_job_roles.down.sql": `DROP TABLE job_role_holder;
DROP TABLE job_role;`,
	"server/migrations/990128_job_roles.up.sql": `CREATE TABLE job_role (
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
	for _, source := range []string{`if m.Role == "admin" {}`, "if (viewer.role\n === 'guest') {}", `roleAllowed(role, "owner", "admin")`, `WHERE m.role IN ('owner', 'admin')`, `case "owner":`, `myROLEName`, `外role部`, `IsWorkspaceAdmin(viewer)`, `case "gueſt":`} {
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

// Guard the GitHub App credential boundary, including method values handed to
// routers. A new caller or direct mint must name its purpose and authorization.
func TestGitHubCredentialIssuanceAllowlist(t *testing.T) {
	type site struct{ file, function, target string }
	type policy struct {
		purpose string
		checks  []string
	}
	const (
		handler = "internal/handler/"
		router  = "cmd/server/router.go"
		snap    = "internal/integrations/ghsnapshot/client.go"
		mintURL = "/access_tokens"
	)
	allow := map[site]policy{
		{router, "NewRouterWithOptions", "IssueDaemonGitHubRepoToken"}:                                     {purpose: "Daemon credential boundary"},
		{router, "NewRouterWithOptions", "AdmitDaemonGitHubRepoRead"}:                                      {purpose: "Daemon GitHub quota admission boundary"},
		{handler + "github_user_identity.go", "IssueDaemonGitHubRepoToken", "handleDaemonGitHubRepoToken"}: {purpose: "Daemon credential boundary"},
		{handler + "github_user_identity.go", "AdmitDaemonGitHubRepoRead", "handleDaemonGitHubRepoToken"}:  {purpose: "Admission-only path with a fixed read quota bucket"},
		{router, "registerPluginActionRoutes", "IssuePluginRepositoryToken"}:                               {purpose: "Plugin installation credential boundary"},
		{handler + "github_user_identity.go", "handleDaemonGitHubRepoToken", "issueWorkspaceRepositoriesToken"}: {
			purpose: "Managed Bot or isolated egress grant for a live task and its workspace-approved repositories",
			checks:  []string{"managedRepoTokenTask", "managedRepoTokenScope", "parseWorkspaceRepos", "managedRepoTokenAllows"},
		},
		{handler + "github_user_identity.go", "handleDaemonGitHubRepoToken", "issuePackageRunToken"}: {
			purpose: "Package-run dispatch with a resolved workspace caller",
			checks:  []string{"managedRepoTokenUser", "requireDaemonWorkspaceAccess", "daemonCredentialSeesWorkspaceConfig"},
		},
		{router, "NewRouterWithOptions", "GetDaemonAppScopePolicy"}: {purpose: "Daemon policy document read boundary"},
		{handler + "app_scope_policy.go", "GetDaemonAppScopePolicy", "workspaceAppScopePolicy"}: {
			purpose: "Read app scope for an authorized running task",
			checks:  []string{"managedRepoTokenTask", "managedRepoTokenScope"},
		},
		{handler + "release_candidate.go", "releaseCandidateRepos", "workspaceAppScopePolicy"}: {
			purpose: "Resolve app scope for release candidate enforcement in the issue workspace",
			checks:  []string{"GetWorkspace", "githubFeaturesEnabled"},
		},
		{handler + "app_scope_policy.go", "workspaceAppScopePolicy", "readRepositoryJSON"}: {
			purpose: "Read the configured policy from the workspace-approved repository",
			checks:  []string{"parseWorkspaceRepos", "managedRepoTokenAllows"},
		},
		{handler + "repository_checkout.go", "RepositoryCheckout", "readRepositoryJSON"}: {
			purpose: "Read-only check for one visible project resource listed in this member's workspace",
			checks:  []string{"loadProjectForResource", "canProposeWorkspaceRepo", "GetProjectResourceInWorkspace", "parseWorkspaceRepos", "managedRepoTokenAllows"},
		},
		{handler + "app_scope_policy.go", "readRepositoryJSON", "requestRepositoriesInstallationToken"}: {
			purpose: "Server-only Contents read on one approved repository through a linked workspace installation",
			checks:  []string{"ListGitHubInstallationsByWorkspace", "EqualFold"},
		},
		{handler + "package_run_token.go", "issuePackageRunToken", "requestRepositoriesInstallationToken"}: {
			purpose: "Metadata grant for a running issue task and one repository in its effective project scope",
			checks:  []string{"requireDaemonTaskAccessWithScope", "resolveClaimProjectContext", "managedRepoTokenAllows"},
		},
		{handler + "plugin_repository_token.go", "IssuePluginRepositoryToken", "requestRepositoriesInstallationToken"}: {
			purpose: "Read grant for an authorized plugin installation and its requested repositories on the linked App",
			checks:  []string{"BearerToken", "pluginCaller", "decodePluginRepositoryTokenRequest", "ListGitHubInstallationsByWorkspace"},
		},
		{handler + "github_user_identity.go", "issueWorkspaceRepositoriesToken", "createRepositoriesInstallationToken"}:      {purpose: "Managed Bot mint after its caller's task and repository checks"},
		{handler + "github_user_identity.go", "createRepositoriesInstallationToken", "requestRepositoriesInstallationToken"}: {purpose: "Managed Bot permission negotiation"},
		{handler + "github_user_identity.go", "handleDaemonGitHubRepoToken", "issueCIWatchToken"}: {
			purpose: "Dispatch the explicit CI watch purpose from the repository token route",
			checks:  []string{"Decode"},
		},
		{handler + "github_ci_watch.go", "issueCIWatchToken", "requestGitHubInstallationToken"}: {
			purpose: "Read grant for the configured watcher PAT and its workspace installation",
			checks:  []string{"PersonalAccessTokenFromContext", "DaemonAuthPathFromContext", "requireWorkspaceMember", "ListGitHubInstallationsByWorkspace", "EqualFold"},
		},
		{handler + "github_user_identity.go", "requestGitHubInstallationToken", mintURL}: {purpose: "GitHub installation credential transport"},
		{handler + "github_user_identity.go", "issueWorkspaceRepositoriesToken", "requestRepositoryInstallationGrant"}: {
			purpose: "Fixed isolated-egress grant after workspace installation selection and task grant reservation",
			checks:  []string{"ListGitHubInstallationsByWorkspace", "EqualFold", "beforeMint"},
		},
		{handler + "github_user_identity.go", "requestRepositoriesInstallationToken", "requestRepositoryInstallationGrant"}:             {purpose: "Existing scoped caller drops a response with invalid repository scope"},
		{handler + "github_user_identity.go", "requestRepositoryInstallationGrant", "requestGitHubInstallationToken"}:                   {purpose: "Request a repository-scoped GitHub grant"},
		{handler + "github.go", "requestRepositoryInstallationToken", mintURL}:                                                          {purpose: "Single-repository GitHub transport"},
		{handler + "github.go", "createRepositoryInstallationToken", "requestRepositoryInstallationToken"}:                              {purpose: "Single-repository permission negotiation"},
		{handler + "github.go", "issueRepositoryToken", "createRepositoryInstallationToken"}:                                            {purpose: "Select the linked workspace installation for a single repository"},
		{handler + "github.go", "issueQoderRepositoryToken", "issueRepositoryToken"}:                                                    {purpose: "Single-repository Qoder bridge mint"},
		{handler + "qoder_connection.go", "runQoderSupervisor", "issueQoderRepositoryToken"}:                                            {purpose: "Internal bridge callback for task-selected repository resources"},
		{handler + "github_local_pr.go", "hydrateExternalGitHubPRForLink", "issueRepositoryToken"}:                                      {purpose: "Server-side metadata hydration for the linked PR repository"},
		{handler + "github.go", "createGitHubInstallationReadToken", mintURL}:                                                           {purpose: "Server-only installation inventory transport"},
		{handler + "github.go", "fetchGitHubInstallationRepositories", "createGitHubInstallationReadToken"}:                             {purpose: "Server-only inventory through the linked installation, revoked on return"},
		{handler + "github_install_ownership.go", "assertUserAdministersInstallationRepositories", "createGitHubInstallationReadToken"}: {purpose: "Compare an OAuth user's admin repository set to the App inventory, revoke on return"},
		{snap, "mintInstallationToken", mintURL}:                                                                                        {purpose: "Server-only snapshot and reconciliation transport"},
		{snap, "installationGrant", "mintInstallationToken"}:                                                                            {purpose: "Refresh the server-only installation cache"},
		{snap, "installationToken", "installationGrant"}:                                                                                {purpose: "Server-only installation REST authentication"},
		{snap, "installationCanRead", "installationGrant"}:                                                                              {purpose: "Check granted snapshot read scopes"},
		{snap, "restDo", "installationToken"}:                                                                                           {purpose: "Attach the server-side grant to GitHub requests"},
		{snap, "PostCommitStatus", "installationGrant"}:                                                                                 {purpose: "Server-side status publication, gated by statuses:write"},
	}
	targets := make(map[string]bool)
	for key := range allow {
		targets[key.target] = true
	}
	seen := make(map[site]bool)
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, decl := range file.Decls {
			name, body := "<package scope>", ast.Node(decl)
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if fn.Body == nil {
					continue
				}
				name, body = fn.Name.Name, fn.Body
			}
			checks := make(map[string]token.Pos)
			ast.Inspect(body, func(node ast.Node) bool {
				var target string
				switch n := node.(type) {
				case *ast.CallExpr:
					var called string
					switch fun := n.Fun.(type) {
					case *ast.Ident:
						called = fun.Name
					case *ast.SelectorExpr:
						called = fun.Sel.Name
					}
					if called != "" && !checks[called].IsValid() {
						checks[called] = n.Pos()
					}
				case *ast.Ident:
					target = n.Name
				case *ast.BasicLit:
					if literal, err := strconv.Unquote(n.Value); err == nil && strings.Contains(literal, mintURL) {
						target = mintURL
					}
				}
				if !targets[target] {
					return true
				}
				key := site{rel, name, target}
				rule, allowed := allow[key]
				if !allowed || seen[key] {
					t.Errorf("%s: unlisted GitHub credential reference from %s to %s", fset.Position(node.Pos()), name, target)
				}
				seen[key] = true
				for _, check := range rule.checks {
					if pos := checks[check]; !pos.IsValid() || pos >= node.Pos() {
						t.Errorf("%s: %s requires %s before credential issuance", fset.Position(node.Pos()), rule.purpose, check)
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key, rule := range allow {
		if !seen[key] {
			t.Errorf("%s: stale GitHub credential allowlist entry %s to %s (%s)", key.file, key.function, key.target, rule.purpose)
		}
	}
}
