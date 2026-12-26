package main

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

func init() { addWorkspaceActions(workspaceCmd, workspaceMemberCmd) }

const workspaceArg = " [workspace-id|slug|prefix]"

func addWorkspaceActions(workspace, member *cobra.Command) {
	invitation := &cobra.Command{Use: "invitation", Short: "See and revoke pending invitations"}
	plugin := &cobra.Command{Use: "plugin", Short: "List, enable and disable installed plugins"}
	workspace.AddCommand(invitation, plugin)

	// Each command takes `fixed` arguments followed by an optional workspace.
	add := func(cmd *cobra.Command, fixed int, run func(cmd *cobra.Command, wsID string, args []string) error) {
		cmd.Args = cobra.RangeArgs(fixed, fixed+1)
		cmd.RunE = func(c *cobra.Command, args []string) error {
			wsID, err := resolveWorkspaceArg(c, args[fixed:])
			if err != nil {
				return err
			}
			if wsID == "" {
				return fmt.Errorf("workspace ID is required: pass it, use --workspace-id or set MULTICA_WORKSPACE_ID")
			}
			return run(c, wsID, args[:fixed])
		}
	}

	add(addAction(invitation, "list"+workspaceArg, "List pending invitations", 0, nil), 0,
		func(cmd *cobra.Command, wsID string, _ []string) error {
			return oneRequest(cmd, http.MethodGet, apiPath("/api/workspaces/%s/invitations", wsID), nil, "")
		})
	add(addRemovalAction(invitation, "revoke <invitation-id>"+workspaceArg, "Revoke a pending invitation", 0, nil), 1,
		func(cmd *cobra.Command, wsID string, args []string) error {
			if err := confirmRemoval(cmd, fmt.Sprintf("Revoke invitation %s?", args[0])); err != nil {
				return err
			}
			return oneRequest(cmd, http.MethodDelete, apiPath("/api/workspaces/%s/invitations/%s", wsID, args[0]), nil, "Invitation revoked.")
		})

	setRole := addAction(member, "set-role <member> <role>"+workspaceArg, "Change a member's role", 0, nil)
	setRole.Flags().StringSlice("project-ids", nil, "Projects a guest may open (required for the guest role)")
	add(setRole, 2, func(cmd *cobra.Command, wsID string, args []string) error {
		role := strings.TrimSpace(args[1])
		ids, _ := cmd.Flags().GetStringSlice("project-ids")
		withProjects := cmd.Flags().Changed("project-ids")
		if withProjects && role != "guest" {
			return fmt.Errorf("--project-ids applies only to the guest role")
		}
		return memberAction(cmd, wsID, args[0], func(s apiRun, path, current string) error {
			// The role route ignores project IDs for someone who is already a
			// guest; their grants have a route of their own.
			if role == "guest" && current == "guest" {
				if !withProjects {
					return fmt.Errorf("already a guest; pass --project-ids to change their projects")
				}
				return sendAndPrint(s.ctx, cmd, s.client, http.MethodPut, path+"/projects", map[string]any{"project_ids": ids}, "Projects updated.")
			}
			body := map[string]any{"role": role}
			if withProjects {
				body["project_ids"] = ids
			}
			return sendAndPrint(s.ctx, cmd, s.client, http.MethodPatch, path, body, "Role changed.")
		})
	})
	add(addRemovalAction(member, "remove <member>"+workspaceArg, "Remove a member from the workspace", 0, nil), 1,
		func(cmd *cobra.Command, wsID string, args []string) error {
			return memberAction(cmd, wsID, args[0], func(s apiRun, path, _ string) error {
				if err := confirmRemoval(cmd, fmt.Sprintf("Remove member %s?", args[0])); err != nil {
					return err
				}
				return sendAndPrint(s.ctx, cmd, s.client, http.MethodDelete, path, nil, "Member removed.")
			})
		})

	add(addAction(plugin, "list"+workspaceArg, "List installed plugins", 0, nil), 0,
		func(cmd *cobra.Command, wsID string, _ []string) error {
			return oneRequest(cmd, http.MethodGet, apiPath("/api/workspaces/%s/plugins", wsID), nil, "")
		})
	for _, verb := range []string{"enable", "disable"} {
		add(addAction(plugin, verb+" <installation-id>"+workspaceArg, strings.ToUpper(verb[:1])+verb[1:]+" an installed plugin", 0, nil), 1,
			func(cmd *cobra.Command, wsID string, args []string) error {
				return oneRequest(cmd, http.MethodPost, apiPath("/api/workspaces/%s/plugins/%s/"+verb, wsID, args[0]), nil, "Plugin "+verb+"d.")
			})
	}
}

// memberAction finds one member by email, name, user ID or member ID.
func memberAction(cmd *cobra.Command, wsID, ref string, run func(s apiRun, path, role string) error) error {
	// A blank name would match every member that lacks an email.
	if ref = strings.TrimSpace(ref); ref == "" {
		return fmt.Errorf("member is required")
	}
	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	var members []map[string]any
	if err := client.GetJSON(ctx, apiPath("/api/workspaces/%s/members", wsID), &members); err != nil {
		return fmt.Errorf("list members: %w", err)
	}
	var found []map[string]any
	for _, m := range members {
		for _, key := range []string{"id", "user_id", "email", "name"} {
			if strings.EqualFold(strVal(m, key), ref) {
				found = append(found, m)
				break
			}
		}
	}
	if len(found) != 1 {
		return fmt.Errorf("%d members match %q; use the email or the ID from `multica workspace member list --output json`", len(found), ref)
	}
	return run(apiRun{client, ctx}, apiPath("/api/workspaces/%s/members/%s", wsID, strVal(found[0], "id")), strVal(found[0], "role"))
}
