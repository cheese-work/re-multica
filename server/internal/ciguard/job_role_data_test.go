package ciguard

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
