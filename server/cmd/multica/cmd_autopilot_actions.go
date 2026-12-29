package main

import (
	"fmt"
	"net/http"

	"github.com/spf13/cobra"
)

func init() { addAutopilotActions(autopilotCmd) }

func addAutopilotActions(autopilot *cobra.Command) {
	addAction(autopilot, "replay-delivery <autopilot-id> <delivery-id>", "Replay a webhook delivery", 2,
		resolvedRequest("autopilot", resolveAutopilotID, http.MethodPost, "/api/autopilots/%s/deliveries/%s/replay", ""))
	addAction(autopilot, "run-get <autopilot-id> <run-id>", "Show one autopilot run", 2,
		resolvedRequest("autopilot", resolveAutopilotID, http.MethodGet, "/api/autopilots/%s/runs/%s", ""))
	// `autopilot get --output json` lists the current collaborators.
	addAction(autopilot, "collaborator-add <autopilot-id> <member-name-or-user-id>", "Let a member edit an autopilot", 2, autopilotCollaborator(false))
	addRemovalAction(autopilot, "collaborator-remove <autopilot-id> <member-name-or-user-id>", "Take a member's edit access away", 2, autopilotCollaborator(true))
}

func autopilotCollaborator(remove bool) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		return resolveAction(cmd, args[0], "autopilot", resolveAutopilotID, func(s apiRun, id string) error {
			_, userID, err := resolveAssignee(s.ctx, s.client, args[1], memberOnlyKinds)
			if err != nil {
				return fmt.Errorf("resolve member: %w", err)
			}
			if remove {
				if err := confirmRemoval(cmd, fmt.Sprintf("Remove collaborator %s?", args[1])); err != nil {
					return err
				}
				return sendAndPrint(s.ctx, cmd, s.client, http.MethodDelete, apiPath("/api/autopilots/%s/collaborators/%s", id, userID), nil, "Collaborator removed.")
			}
			return sendAndPrint(s.ctx, cmd, s.client, http.MethodPost, apiPath("/api/autopilots/%s/collaborators", id), map[string]string{"user_id": userID}, "Collaborator added.")
		})
	}
}
