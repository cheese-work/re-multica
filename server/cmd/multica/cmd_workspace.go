package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/transitiongate"
)

var workspaceCmd = &cobra.Command{
	Use:   "workspace",
	Short: "Work with workspaces",
}

var workspaceListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all workspaces you belong to",
	Long:  "List all workspaces you belong to. In an agent run, only the workspace the run belongs to is listed; the owner's other workspaces are left out.",
	RunE:  runWorkspaceList,
}

var workspaceCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Create a workspace",
	Long: "Creates a new workspace and adds you as its owner. Both --name and " +
		"--slug are required; the slug is permanent (lowercase letters, digits, " +
		"and hyphens) and cannot be changed after creation.\n\n" +
		"Creating a workspace does NOT change the current default workspace for " +
		"this profile — run 'multica workspace switch <slug>' afterward if you " +
		"want subsequent commands to target the new workspace.",
	Example: "  multica workspace create --name \"Support Team\" --slug support-team --issue-prefix SUP",
	Args:    cobra.NoArgs,
	RunE:    runWorkspaceCreate,
}

var workspaceGetCmd = &cobra.Command{
	Use:   "get [workspace-id|slug|prefix]",
	Short: "Get workspace details",
	Long: "Prints the full details of a workspace. The argument accepts a full " +
		"UUID, a slug, or a short UUID prefix (≥4 hex chars) as shown in " +
		"'workspace list'. If omitted, the current default workspace is used.",
	Args: cobra.MaximumNArgs(1),
	RunE: runWorkspaceGet,
}

var workspaceMemberCmd = &cobra.Command{
	Use:   "member",
	Short: "Manage workspace members",
}

var workspaceMemberListCmd = &cobra.Command{
	Use:   "list [workspace-id|slug|prefix]",
	Short: "List workspace members",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runWorkspaceMembers,
}

var workspaceMemberInviteCmd = &cobra.Command{
	Use:   "invite <email> [workspace-id|slug|prefix]",
	Short: "Invite a member to a workspace by email",
	Long: "Sends a workspace invitation to an email address. The invitee gets a " +
		"pending invitation they must accept before they join — this does not " +
		"add them instantly. The optional workspace argument accepts a full " +
		"UUID, a slug, or a short UUID prefix (≥4 hex chars) as shown in " +
		"'workspace list'; if omitted the current default workspace is used " +
		"(--workspace-id / MULTICA_WORKSPACE_ID / profile default).\n\n" +
		"Role defaults to 'member'; pass '--role admin' to invite an admin. " +
		"Owners cannot be invited.",
	Args: cobra.RangeArgs(1, 2),
	RunE: runWorkspaceMemberInvite,
}

var workspaceMemberInvitationsCmd = &cobra.Command{
	Use:   "invitations [workspace-id|slug|prefix]",
	Short: "List pending workspace invitations",
	Long: "Lists pending invitations for a workspace that have not yet been accepted. " +
		"The optional workspace argument accepts a full UUID, a slug, or a short UUID " +
		"prefix (≥4 hex chars) as shown in 'workspace list'; if omitted the current " +
		"default workspace is used (--workspace-id / MULTICA_WORKSPACE_ID / profile default).",
	Args: cobra.MaximumNArgs(1),
	RunE: runWorkspaceMemberInvitations,
}

var workspaceUpdateCmd = &cobra.Command{
	Use:   "update [workspace-id|slug|prefix]",
	Short: "Update workspace metadata (admin/owner only)",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runWorkspaceUpdate,
}

var workspaceSwitchCmd = &cobra.Command{
	Use:   "switch <workspace-id|slug|prefix>",
	Short: "Set the default workspace for this profile",
	Long: "Sets the default workspace for the current profile after verifying you " +
		"have access to it. Accepts a full UUID, a slug, or a short UUID " +
		"prefix (≥4 hex chars) as shown in 'workspace list'. Subsequent " +
		"commands without --workspace-id or MULTICA_WORKSPACE_ID will target " +
		"this workspace.\n\n" +
		"Resolution priority (highest to lowest): --workspace-id flag, " +
		"MULTICA_WORKSPACE_ID env, profile default (set by this command).\n\n" +
		"For low-level use, 'multica config set workspace_id <id>' writes the " +
		"same setting without verification.",
	Args: exactArgs(1),
	RunE: runWorkspaceSwitch,
}

var workspaceMcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Manage the workspace's MCP server library",
	Long: "Manages the workspace's library of MCP servers. A server added here " +
		"is given to NO agent: it reaches an agent only when someone assigns it " +
		"to that agent ('multica agent mcp add'), which also carries a per-agent " +
		"on/off toggle. Same shape as workspace skills.\n\n" +
		"The stored configuration is write-only: reads return the server names " +
		"and transports, never the urls, commands, headers, or env.",
}

var workspaceMcpListCmd = &cobra.Command{
	Use:   "list [workspace-id|slug|prefix]",
	Short: "List the workspace's MCP servers",
	Long: "Lists the workspace MCP library by name and transport. The stored " +
		"configuration itself is write-only and is never returned — to anyone, " +
		"including owners — because MCP entries routinely embed API tokens and a " +
		"session URL is a credential on its own.",
	Args: cobra.MaximumNArgs(1),
	RunE: runWorkspaceMcpList,
}

var workspaceMcpAddCmd = &cobra.Command{
	Use:   "add <server-name> [workspace-id|slug|prefix]",
	Short: "Add an MCP server to the workspace library (admin/owner only)",
	Long: "Adds an MCP server to the workspace library. It is assigned to no " +
		"agent — use 'multica agent mcp add <agent-id> <server-id>' to give it to " +
		"one.\n\n" +
		"The payload is a single server entry, the same object shape that sits " +
		"under a name in \"mcpServers\". Prefer --server-config-file or " +
		"--server-config-stdin: MCP entries routinely carry API tokens, and an " +
		"inline value ends up in shell history and 'ps'.",
	Example: "  multica workspace mcp add linear --server-config-file ./linear.json\n" +
		"  echo '{\"type\":\"http\",\"url\":\"https://mcp.example\"}' | multica workspace mcp add example --server-config-stdin",
	Args: cobra.RangeArgs(1, 2),
	RunE: runWorkspaceMcpAdd,
}

var workspaceMcpUpdateCmd = &cobra.Command{
	Use:   "update <server-id> [workspace-id|slug|prefix]",
	Short: "Rename or replace a workspace MCP server (admin/owner only)",
	Long: "Renames a server, replaces its configuration, or both. Agents keep " +
		"their assignment across a rename because assignments key off the server " +
		"id, not its name.",
	Args: cobra.RangeArgs(1, 2),
	RunE: runWorkspaceMcpUpdate,
}

var workspaceMcpRemoveCmd = &cobra.Command{
	Use:   "remove <server-id> [workspace-id|slug|prefix]",
	Short: "Remove an MCP server from the workspace library (admin/owner only)",
	Long: "Removes the server from the library and from every agent it was " +
		"assigned to.",
	Args: cobra.RangeArgs(1, 2),
	RunE: runWorkspaceMcpRemove,
}

func init() {
	workspaceCmd.AddCommand(workspaceListCmd, workspaceCreateCmd, workspaceGetCmd, workspaceMemberCmd,
		workspaceUpdateCmd, workspaceSwitchCmd, workspaceMcpCmd)
	workspaceMemberCmd.AddCommand(workspaceMemberListCmd, workspaceMemberInviteCmd, workspaceMemberInvitationsCmd)
	workspaceMcpCmd.AddCommand(workspaceMcpListCmd, workspaceMcpAddCmd, workspaceMcpUpdateCmd, workspaceMcpRemoveCmd)

	workspaceListCmd.Flags().String("output", "table", "Output format: table or json")
	workspaceListCmd.Flags().Bool("full-id", false, "Show full UUIDs in table output")
	workspaceCreateCmd.Flags().String("name", "", "Workspace name")
	workspaceCreateCmd.Flags().String("slug", "", "Workspace slug")
	workspaceCreateCmd.Flags().String("description", "", "Workspace description (preserves literal text. Use --description-stdin for multi-line input)")
	workspaceCreateCmd.Flags().Bool("description-stdin", false, "Read description from stdin (preserves multi-line content verbatim)")
	workspaceCreateCmd.Flags().String("context", "", "Workspace context (preserves literal text. Use --context-stdin for multi-line input)")
	workspaceCreateCmd.Flags().Bool("context-stdin", false, "Read context from stdin (preserves multi-line content verbatim)")
	workspaceCreateCmd.Flags().String("issue-prefix", "", "Issue prefix (uppercased server-side)")
	workspaceMemberListCmd.Flags().String("output", "table", "Output format: table or json")
	workspaceMemberInviteCmd.Flags().String("role", "member", "Member role to grant: member or admin (owner is not allowed)")
	workspaceMemberInviteCmd.Flags().String("output", "table", "Output format: table or json")
	workspaceMemberInvitationsCmd.Flags().String("output", "table", "Output format: table or json")

	workspaceUpdateCmd.Flags().String("name", "", "New workspace name")
	workspaceUpdateCmd.Flags().String("description", "", "New description (preserves literal text. Use --description-stdin for multi-line input)")
	workspaceUpdateCmd.Flags().Bool("description-stdin", false, "Read description from stdin (preserves multi-line content verbatim)")
	workspaceUpdateCmd.Flags().String("context", "", "New workspace context (preserves literal text. Use --context-stdin for multi-line input)")
	workspaceUpdateCmd.Flags().Bool("context-stdin", false, "Read context from stdin (preserves multi-line content verbatim)")
	workspaceUpdateCmd.Flags().String("issue-prefix", "", "New issue prefix (uppercased server-side)")
	workspaceUpdateCmd.Flags().Bool("runtime-capacity-spill-enabled", false, "Move eligible queued runs when a machine is full")
	workspaceUpdateCmd.Flags().Bool("runtime-capacity-spill-observe", false, "Record queued waits on full machines in server logs")
	workspaceUpdateCmd.Flags().String("transition-evidence-gate", "", "Enable the evidence gate for one GitHub owner/repo, or turn it off with 'off'")

	// Same three mutually-exclusive secret-safe channels as `agent update`,
	// resolved by the shared resolveMcpJSONObject so every surface agrees on
	// what a valid payload is.
	workspaceMcpAddCmd.Flags().String("server-config", "", "Server entry as JSON (avoid: lands in shell history)")
	workspaceMcpAddCmd.Flags().Bool("server-config-stdin", false, "Read the server entry JSON from stdin")
	workspaceMcpAddCmd.Flags().String("server-config-file", "", "Read the server entry JSON from a file")
	workspaceMcpUpdateCmd.Flags().String("name", "", "New server name")
	workspaceMcpUpdateCmd.Flags().String("server-config", "", "Replacement server entry as JSON (avoid: lands in shell history)")
	workspaceMcpUpdateCmd.Flags().Bool("server-config-stdin", false, "Read the replacement server entry JSON from stdin")
	workspaceMcpUpdateCmd.Flags().String("server-config-file", "", "Read the replacement server entry JSON from a file")
	for _, cmd := range []*cobra.Command{workspaceCreateCmd, workspaceGetCmd, workspaceUpdateCmd,
		workspaceMcpListCmd, workspaceMcpAddCmd, workspaceMcpUpdateCmd, workspaceMcpRemoveCmd} {
		cmd.Flags().String("output", "json", "Output format: table or json")
	}
}

// workspaceSummary is the subset of fields the CLI needs from /api/workspaces
// to drive list and switch. Keeping it here (instead of using the full
// WorkspaceResponse) avoids a dependency on the handler package.
type workspaceSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

// fetchWorkspaces lists all workspaces the authenticated user belongs to. It
// is shared by `list` and `switch` so both see the same access-controlled view
// of workspaces.
func fetchWorkspaces(ctx context.Context, cmd *cobra.Command) ([]workspaceSummary, error) {
	serverURL := resolveServerURL(cmd)
	token := resolveToken(cmd)
	if token == "" {
		return nil, fmt.Errorf("not authenticated: run 'multica login' first%s", daemonPortOnlyContextHint())
	}

	client := cli.NewAPIClient(serverURL, "", token)
	var workspaces []workspaceSummary
	if err := client.GetJSON(ctx, "/api/workspaces", &workspaces); err != nil {
		return nil, fmt.Errorf("list workspaces: %w", err)
	}
	return workspaces, nil
}

func runWorkspaceList(cmd *cobra.Command, _ []string) error {
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	workspaces, err := fetchWorkspaces(ctx, cmd)
	if err != nil {
		return err
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, workspaces)
	}

	if len(workspaces) == 0 {
		fmt.Fprintln(os.Stderr, "No workspaces found.")
		return nil
	}

	currentID := resolveWorkspaceID(cmd)
	fullID, _ := cmd.Flags().GetBool("full-id")
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "\tID\tNAME\tSLUG")
	for _, ws := range workspaces {
		marker := " "
		if ws.ID == currentID {
			marker = "*"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", marker, displayID(ws.ID, fullID), ws.Name, ws.Slug)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if currentID != "" {
		fmt.Fprintln(os.Stderr, "\n* = current default workspace (use 'multica workspace switch <id|slug|prefix>' to change)")
	} else {
		fmt.Fprintln(os.Stderr, "\nNo default workspace set. Use 'multica workspace switch <id|slug|prefix>' to pick one.")
	}
	fmt.Fprintln(os.Stderr, "Tip: pass the ID column, SLUG, or full UUID (--full-id) to 'workspace get/update/switch'.")
	return nil
}

func buildWorkspaceCreateBody(cmd *cobra.Command) (map[string]any, error) {
	name, _ := cmd.Flags().GetString("name")
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("--name is required")
	}

	// The server requires both name and slug (POST /api/workspaces returns 400
	// without them) and the slug is immutable after creation, so it must be
	// chosen explicitly here rather than silently omitted.
	slug, _ := cmd.Flags().GetString("slug")
	if strings.TrimSpace(slug) == "" {
		return nil, fmt.Errorf("--slug is required")
	}

	// A single stdin stream cannot feed two fields: whichever field reads first
	// drains it and the other gets EOF. Reject the ambiguous combination up
	// front instead of surfacing a misleading "content is empty" error.
	descStdin, _ := cmd.Flags().GetBool("description-stdin")
	ctxStdin, _ := cmd.Flags().GetBool("context-stdin")
	if descStdin && ctxStdin {
		return nil, fmt.Errorf("--description-stdin and --context-stdin cannot be combined; a single stdin cannot feed both fields — pass one of them inline")
	}

	body := map[string]any{"name": name, "slug": slug}
	if err := addWorkspaceTextFields(cmd, body); err != nil {
		return nil, err
	}
	if cmd.Flags().Changed("issue-prefix") {
		v, _ := cmd.Flags().GetString("issue-prefix")
		if strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("--issue-prefix cannot be empty; omit it to use the server-generated prefix")
		}
		body["issue_prefix"] = v
	}
	return body, nil
}

func addWorkspaceTextFields(cmd *cobra.Command, body map[string]any) error {
	for _, name := range []string{"description", "context"} {
		if cmd.Flags().Changed(name) || cmd.Flags().Changed(name+"-stdin") {
			value, _, err := resolveTextFlag(cmd, name)
			if err != nil {
				return err
			}
			body[name] = value
		}
	}
	return nil
}

func runWorkspaceCreate(cmd *cobra.Command, _ []string) error {
	body, err := buildWorkspaceCreateBody(cmd)
	if err != nil {
		return err
	}

	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	client.WorkspaceID = ""
	defer cancel()

	var ws map[string]any
	if err := client.PostJSON(ctx, "/api/workspaces", body, &ws); err != nil {
		return fmt.Errorf("create workspace: %w", err)
	}
	return printWorkspace(cmd, ws)
}

// resolveWorkspaceByIDOrSlug looks up a workspace in the caller's accessible
// list by full UUID, slug (case-insensitive), or short UUID prefix (≥4 hex
// chars). The matching order is exact UUID → exact slug → prefix, so a slug
// that happens to be a hex string can never be shadowed by a colliding UUID
// prefix. Returns an error if no workspace matches, which doubles as the
// "access denied / does not exist" check — the server only returns workspaces
// the user is a member of, so a match implies access.
func resolveWorkspaceByIDOrSlug(workspaces []workspaceSummary, target string) (workspaceSummary, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return workspaceSummary{}, fmt.Errorf("workspace id, slug, or id prefix is required")
	}
	// Slug comparison is case-insensitive (slugs are stored lowercase on the
	// server, but tolerate user-typed uppercase). UUIDs are also case-
	// insensitive in canonical form, so the lowering is safe for both.
	lowered := strings.ToLower(target)
	for _, ws := range workspaces {
		if strings.ToLower(ws.ID) == lowered {
			return ws, nil
		}
	}
	for _, ws := range workspaces {
		if ws.Slug != "" && strings.ToLower(ws.Slug) == lowered {
			return ws, nil
		}
	}

	// Fall back to short UUID prefix matching, so values copied from
	// `workspace list`'s default (truncated) ID column round-trip back into
	// get/update/switch. normalizeUUIDPrefix enforces ≥4 hex chars to avoid
	// surprises from arbitrary substrings.
	if prefix, err := normalizeUUIDPrefix(target); err == nil {
		matches := make([]workspaceSummary, 0, 1)
		for _, ws := range workspaces {
			if strings.HasPrefix(compactUUID(ws.ID), prefix) {
				matches = append(matches, ws)
			}
		}
		switch len(matches) {
		case 0:
			// fall through to the not-found error below
		case 1:
			return matches[0], nil
		default:
			return workspaceSummary{}, ambiguousWorkspacePrefixError(target, matches)
		}
	}

	return workspaceSummary{}, fmt.Errorf("workspace %q not found or you do not have access; run 'multica workspace list' to see options", target)
}

func ambiguousWorkspacePrefixError(input string, matches []workspaceSummary) error {
	parts := make([]string, 0, len(matches))
	for _, m := range matches {
		label := m.Name
		if m.Slug != "" {
			label = fmt.Sprintf("%s (%s)", m.Name, m.Slug)
		}
		parts = append(parts, fmt.Sprintf("  %s  %s", m.ID, label))
	}
	return fmt.Errorf("ambiguous workspace id prefix %q; matches:\n%s\nUse more characters, the slug, or the full UUID", input, strings.Join(parts, "\n"))
}

// resolveWorkspaceRef fetches the caller's workspaces and resolves the input
// (UUID, slug, or short UUID prefix) to a workspaceSummary. Shared by
// `workspace get`, `workspace update`, `workspace member list`, and
// `workspace switch` so all four accept the same identifiers users see in
// `workspace list`.
func resolveWorkspaceRef(ctx context.Context, cmd *cobra.Command, input string) (workspaceSummary, error) {
	target := strings.TrimSpace(input)
	if target == "" {
		return workspaceSummary{}, fmt.Errorf("workspace id, slug, or id prefix is required")
	}
	workspaces, err := fetchWorkspaces(ctx, cmd)
	if err != nil {
		return workspaceSummary{}, err
	}
	return resolveWorkspaceByIDOrSlug(workspaces, target)
}

func runWorkspaceSwitch(cmd *cobra.Command, args []string) error {
	if err := requireHumanLocalCommand("workspace switch"); err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	ws, err := resolveWorkspaceRef(ctx, cmd, args[0])
	if err != nil {
		return err
	}

	profile := resolveProfile(cmd)
	cfg, err := cli.LoadCLIConfigForProfile(profile)
	if err != nil {
		return err
	}
	cfg.WorkspaceID = ws.ID
	if err := cli.SaveCLIConfigForProfile(cfg, profile); err != nil {
		return err
	}

	fmt.Fprintf(os.Stdout, "Switched to workspace: %s (%s)\n", ws.Name, ws.ID)
	return nil
}

// resolveWorkspaceArg returns the canonical UUID for a workspace command that
// takes an optional `[workspace-id]` arg. When the arg is supplied it is
// resolved against the caller's workspace list (UUID, slug, or short prefix);
// when omitted it falls back to the standard --workspace-id / env / profile
// resolution chain. A full UUID is forwarded as-is to avoid an extra /api/workspaces
// round trip; access control is enforced by the downstream endpoint.
func resolveWorkspaceArg(cmd *cobra.Command, args []string) (string, error) {
	if len(args) > 0 {
		trimmed := strings.TrimSpace(args[0])
		if uuidRegexp.MatchString(trimmed) {
			return trimmed, nil
		}
		ctx, cancel := cli.APIContext(context.Background())
		defer cancel()
		ws, err := resolveWorkspaceRef(ctx, cmd, trimmed)
		if err != nil {
			return "", err
		}
		return ws.ID, nil
	}
	if wsID := resolveWorkspaceID(cmd); wsID != "" {
		return wsID, nil
	}
	return "", fmt.Errorf("workspace ID is required: pass an id/slug/prefix, use --workspace-id or set MULTICA_WORKSPACE_ID")
}

func runWorkspaceGet(cmd *cobra.Command, args []string) error {
	wsID, err := resolveWorkspaceArg(cmd, args)
	if err != nil {
		return err
	}

	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()

	var ws map[string]any
	if err := client.GetJSON(ctx, "/api/workspaces/"+wsID, &ws); err != nil {
		return fmt.Errorf("get workspace: %w", err)
	}

	return printWorkspace(cmd, ws)
}

func printWorkspace(cmd *cobra.Command, ws map[string]any) error {
	output, _ := cmd.Flags().GetString("output")
	if output == "table" {
		headers := []string{"ID", "NAME", "SLUG", "DESCRIPTION", "CONTEXT"}
		rows := [][]string{{
			strVal(ws, "id"),
			strVal(ws, "name"),
			strVal(ws, "slug"),
			clipConsoleText(strVal(ws, "description"), 60),
			clipConsoleText(strVal(ws, "context"), 60),
		}}
		cli.PrintTable(os.Stdout, headers, rows)
		return nil
	}

	return cli.PrintJSON(os.Stdout, ws)
}

// buildWorkspaceUpdateBody assembles the PATCH payload from the flags the
// caller actually set, mirroring server/internal/handler/workspace.go's
// UpdateWorkspaceRequest. Only fields whose flag is Changed() are emitted, so
// the caller cannot accidentally clobber a field they did not pass.
func buildWorkspaceUpdateBody(cmd *cobra.Command) (map[string]any, error) {
	body := map[string]any{}
	if cmd.Flags().Changed("name") {
		v, _ := cmd.Flags().GetString("name")
		body["name"] = v
	}
	if err := addWorkspaceTextFields(cmd, body); err != nil {
		return nil, err
	}
	if cmd.Flags().Changed("issue-prefix") {
		v, _ := cmd.Flags().GetString("issue-prefix")
		// The handler silently skips an empty prefix (workspace.go:274), so
		// `--issue-prefix ""` would otherwise return 200 without changing
		// anything. Reject it here so the failure is visible.
		if strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("--issue-prefix cannot be empty; clearing the prefix is not supported")
		}
		body["issue_prefix"] = v
	}
	for _, flag := range []string{"runtime-capacity-spill-observe", "runtime-capacity-spill-enabled"} {
		if cmd.Flags().Changed(flag) {
			enabled, _ := cmd.Flags().GetBool(flag)
			body[strings.ReplaceAll(flag, "-", "_")] = enabled
		}
	}
	if cmd.Flags().Changed("transition-evidence-gate") {
		value, _ := cmd.Flags().GetString("transition-evidence-gate")
		gate := transitiongate.Switch{Enabled: value != "off"}
		if gate.Enabled {
			gate.Repository = strings.ToLower(value)
		}
		if err := gate.Validate(); err != nil {
			return nil, err
		}
		body[transitiongate.SettingKey] = gate
	}
	return body, nil
}

func runWorkspaceUpdate(cmd *cobra.Command, args []string) error {
	wsID, err := resolveWorkspaceArg(cmd, args)
	if err != nil {
		return err
	}

	body, err := buildWorkspaceUpdateBody(cmd)
	if err != nil {
		return err
	}
	if len(body) == 0 && !cmd.Flags().Changed("ask-guard-mode") {
		return fmt.Errorf("no fields to update; use --help to list workspace update flags")
	}

	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()

	if err := addAskGuardMode(ctx, cmd, client, wsID, body); err != nil {
		return err
	}
	var ws map[string]any
	if err := client.PatchJSON(ctx, "/api/workspaces/"+wsID, body, &ws); err != nil {
		return fmt.Errorf("update workspace: %w", err)
	}

	settings, _ := ws["settings"].(map[string]any)
	for _, setting := range []string{"runtime_capacity_spill_observe", "runtime_capacity_spill_enabled"} {
		if enabled, sent := body[setting]; sent && settings[setting] != enabled {
			return fmt.Errorf("server did not confirm %s", setting)
		}
	}
	if gate, sent := body[transitiongate.SettingKey].(transitiongate.Switch); sent {
		saved, _ := settings[transitiongate.SettingKey].(map[string]any)
		if saved["enabled"] != gate.Enabled || (gate.Enabled && saved["repository"] != gate.Repository) {
			return fmt.Errorf("server did not confirm the requested transition evidence gate setting")
		}
	}

	return printWorkspace(cmd, ws)
}

func runWorkspaceMcpList(cmd *cobra.Command, args []string) error {
	wsID, err := resolveWorkspaceArg(cmd, args)
	if err != nil {
		return err
	}

	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()

	var servers []workspaceMcpServer
	if err := client.GetJSON(ctx, "/api/workspaces/"+wsID+"/mcp-servers", &servers); err != nil {
		return fmt.Errorf("list workspace mcp servers: %w", err)
	}

	return printWorkspaceMcpServers(cmd, servers)
}

func runWorkspaceMcpAdd(cmd *cobra.Command, args []string) error {
	serverName := strings.TrimSpace(args[0])
	if serverName == "" {
		return fmt.Errorf("server name must not be empty")
	}
	wsID, err := resolveWorkspaceArg(cmd, args[1:])
	if err != nil {
		return err
	}

	entry, ok, err := resolveMcpJSONObject(cmd, "server-config", false)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("one of --server-config, --server-config-stdin, or --server-config-file is required")
	}

	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()

	var server workspaceMcpServer
	body := map[string]any{"name": serverName, "config": entry}
	if err := client.PostJSON(ctx, "/api/workspaces/"+wsID+"/mcp-servers", body, &server); err != nil {
		return fmt.Errorf("add workspace mcp server: %w", err)
	}

	return printWorkspaceMcpServers(cmd, []workspaceMcpServer{server})
}

func runWorkspaceMcpUpdate(cmd *cobra.Command, args []string) error {
	serverID := strings.TrimSpace(args[0])
	if serverID == "" {
		return fmt.Errorf("server ID must not be empty")
	}
	wsID, err := resolveWorkspaceArg(cmd, args[1:])
	if err != nil {
		return err
	}

	body := map[string]any{}
	if cmd.Flags().Changed("name") {
		name, _ := cmd.Flags().GetString("name")
		body["name"] = strings.TrimSpace(name)
	}
	entry, ok, err := resolveMcpJSONObject(cmd, "server-config", false)
	if err != nil {
		return err
	}
	if ok {
		body["config"] = entry
	}
	if len(body) == 0 {
		return fmt.Errorf("nothing to update; pass --name and/or one of --server-config, --server-config-stdin, --server-config-file")
	}

	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()

	var server workspaceMcpServer
	path := "/api/workspaces/" + wsID + "/mcp-servers/" + url.PathEscape(serverID)
	if err := client.PutJSON(ctx, path, body, &server); err != nil {
		return fmt.Errorf("update workspace mcp server: %w", err)
	}

	return printWorkspaceMcpServers(cmd, []workspaceMcpServer{server})
}

func runWorkspaceMcpRemove(cmd *cobra.Command, args []string) error {
	serverID := strings.TrimSpace(args[0])
	if serverID == "" {
		return fmt.Errorf("server ID must not be empty")
	}
	wsID, err := resolveWorkspaceArg(cmd, args[1:])
	if err != nil {
		return err
	}

	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()

	path := "/api/workspaces/" + wsID + "/mcp-servers/" + url.PathEscape(serverID)
	if err := client.DeleteJSON(ctx, path); err != nil {
		return fmt.Errorf("remove workspace mcp server: %w", err)
	}

	fmt.Fprintf(os.Stdout, "removed MCP server %s\n", serverID)
	return nil
}

// workspaceMcpServer is the CLI's half of the write-only boundary. Decoding
// into named fields — rather than a map[string]any that gets re-encoded —
// means a server that regressed to returning a stored entry, or a `url` /
// `headers` inside one, cannot reach stdout through ANY output format. Fields
// not declared here are dropped by encoding/json.
type workspaceMcpServer struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Transport string `json:"transport"`
	// Only set on an agent's assignment list; nil in the workspace library.
	Enabled *bool `json:"enabled,omitempty"`
}

// printWorkspaceMcpServers renders an MCP server list. There is no entry to
// print in either format: the API never returns a stored configuration, and
// the type above is what guarantees this command cannot print one even if the
// API changed its mind.
func printWorkspaceMcpServers(cmd *cobra.Command, servers []workspaceMcpServer) error {
	output, _ := cmd.Flags().GetString("output")
	if output != "table" {
		return cli.PrintJSON(os.Stdout, servers)
	}

	if len(servers) == 0 {
		fmt.Fprintln(os.Stdout, "no MCP servers")
		return nil
	}
	rows := make([][]string, 0, len(servers))
	for _, server := range servers {
		status := ""
		if server.Enabled != nil {
			status = "enabled"
			if !*server.Enabled {
				status = "disabled"
			}
		}
		rows = append(rows, []string{server.ID, server.Name, server.Transport, status})
	}
	cli.PrintTable(os.Stdout, []string{"ID", "NAME", "TRANSPORT", "STATUS"}, rows)
	return nil
}

func runWorkspaceMembers(cmd *cobra.Command, args []string) error {
	wsID, err := resolveWorkspaceArg(cmd, args)
	if err != nil {
		return err
	}

	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()

	var members []map[string]any
	if err := client.GetJSON(ctx, "/api/workspaces/"+wsID+"/members", &members); err != nil {
		return fmt.Errorf("list members: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, members)
	}

	headers := []string{"USER ID", "NAME", "EMAIL", "ROLE"}
	rows := make([][]string, 0, len(members))
	for _, m := range members {
		rows = append(rows, []string{
			strVal(m, "user_id"),
			strVal(m, "name"),
			strVal(m, "email"),
			strVal(m, "role"),
		})
	}
	cli.PrintTable(os.Stdout, headers, rows)
	return nil
}

func runWorkspaceMemberInvite(cmd *cobra.Command, args []string) error {
	email := strings.ToLower(strings.TrimSpace(args[0]))
	if email == "" {
		return fmt.Errorf("email is required")
	}

	// Validate the role client-side to fail fast with a clear message; the
	// server enforces the same rule (normalizeMemberRole rejects unknown roles
	// and CreateInvitation refuses owner). Keep the accepted set in sync.
	role, _ := cmd.Flags().GetString("role")
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		role = "member"
	}
	switch role {
	case "member", "admin":
	case "owner":
		return fmt.Errorf("cannot invite as owner; use --role member or --role admin")
	default:
		return fmt.Errorf("invalid --role %q; expected member or admin", role)
	}

	wsID, err := resolveWorkspaceArg(cmd, args[1:])
	if err != nil {
		return err
	}

	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()

	body := map[string]any{"email": email, "role": role}
	var inv map[string]any
	if err := client.PostJSON(ctx, "/api/workspaces/"+wsID+"/members", body, &inv); err != nil {
		return fmt.Errorf("invite member: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, inv)
	}

	fmt.Fprintf(os.Stdout, "Invitation sent to %s (role: %s, status: %s)\n",
		strVal(inv, "invitee_email"), strVal(inv, "role"), strVal(inv, "status"))
	return nil
}

func runWorkspaceMemberInvitations(cmd *cobra.Command, args []string) error {
	output, _ := cmd.Flags().GetString("output")
	output = strings.ToLower(strings.TrimSpace(output))
	if output == "" {
		output = "table"
	}
	if output != "table" && output != "json" {
		return fmt.Errorf("invalid --output %q; expected table or json", output)
	}

	wsID, err := resolveWorkspaceArg(cmd, args)
	if err != nil {
		return err
	}
	if wsID == "" {
		return fmt.Errorf("workspace ID is required: pass an id/slug/prefix as argument or set MULTICA_WORKSPACE_ID")
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	client.WorkspaceID = wsID

	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var invitations []map[string]any
	if err := client.GetJSON(ctx, "/api/workspaces/"+url.PathEscape(wsID)+"/invitations", &invitations); err != nil {
		return fmt.Errorf("list invitations: %w", err)
	}
	if invitations == nil {
		invitations = []map[string]any{}
	}

	if output == "json" {
		return cli.PrintJSON(os.Stdout, invitations)
	}

	if len(invitations) == 0 {
		fmt.Fprintln(os.Stdout, "no pending invitations")
		return nil
	}

	headers := []string{"ID", "EMAIL", "ROLE", "STATUS", "INVITED BY", "EXPIRES AT"}
	rows := make([][]string, 0, len(invitations))
	for _, inv := range invitations {
		invitedBy := strVal(inv, "inviter_name")
		if invitedBy == "" {
			invitedBy = strVal(inv, "inviter_email")
		}
		if invitedBy == "" {
			invitedBy = strVal(inv, "inviter_id")
		}
		rows = append(rows, []string{
			strVal(inv, "id"),
			strVal(inv, "invitee_email"),
			strVal(inv, "role"),
			strVal(inv, "status"),
			invitedBy,
			strVal(inv, "expires_at"),
		})
	}
	cli.PrintTable(os.Stdout, headers, rows)
	return nil
}
