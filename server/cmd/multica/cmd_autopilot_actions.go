package main

import (
	"fmt"
	"net/http"

	"github.com/spf13/cobra"
)

func init() { addAutopilotActions(autopilotCmd) }

func addAutopilotActions(autopilot *cobra.Command) {
	addAction(autopilot, "replay-delivery <autopilot-id> <delivery-id>", "Replay a webhook delivery", 2,
		autopilotAction(func(id string, args []string, cmd *cobra.Command) error {
			return oneRequest(cmd, http.MethodPost, apiPath("/api/autopilots/%s/deliveries/%s/replay", id, args[1]), nil, "")
		}))
	addAction(autopilot, "run-get <autopilot-id> <run-id>", "Show one autopilot run", 2,
		autopilotAction(func(id string, args []string, cmd *cobra.Command) error {
			return oneRequest(cmd, http.MethodGet, apiPath("/api/autopilots/%s/runs/%s", id, args[1]), nil, "")
		}))
	// `autopilot get --output json` lists the current collaborators.
	addAction(autopilot, "collaborator-add <autopilot-id> <member-name-or-user-id>", "Let a member edit an autopilot", 2,
		autopilotAction(func(id string, args []string, cmd *cobra.Command) error {
			client, ctx, cancel, err := apiSession(cmd)
			if err != nil {
				return err
			}
			defer cancel()
			_, userID, err := resolveAssignee(ctx, client, args[1], memberOnlyKinds)
			if err != nil {
				return fmt.Errorf("resolve member: %w", err)
			}
			return sendAndPrint(ctx, cmd, client, http.MethodPost, apiPath("/api/autopilots/%s/collaborators", id),
				map[string]string{"user_id": userID}, "Collaborator added.")
		}))
	addRemovalAction(autopilot, "collaborator-remove <autopilot-id> <member-name-or-user-id>", "Take a member's edit access away", 2,
		autopilotAction(func(id string, args []string, cmd *cobra.Command) error {
			client, ctx, cancel, err := apiSession(cmd)
			if err != nil {
				return err
			}
			defer cancel()
			_, userID, err := resolveAssignee(ctx, client, args[1], memberOnlyKinds)
			if err != nil {
				return fmt.Errorf("resolve member: %w", err)
			}
			if err := confirmRemoval(cmd, fmt.Sprintf("Remove collaborator %s?", args[1])); err != nil {
				return err
			}
			return sendAndPrint(ctx, cmd, client, http.MethodDelete, apiPath("/api/autopilots/%s/collaborators/%s", id, userID),
				nil, "Collaborator removed.")
		}))
}

// autopilotAction resolves the first argument, which may be a short ID.
func autopilotAction(run func(id string, args []string, cmd *cobra.Command) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		client, ctx, cancel, err := apiSession(cmd)
		if err != nil {
			return err
		}
		defer cancel()
		ref, err := resolveAutopilotID(ctx, client, args[0])
		if err != nil {
			return fmt.Errorf("resolve autopilot: %w", err)
		}
		return run(ref.ID, args, cmd)
	}
}
