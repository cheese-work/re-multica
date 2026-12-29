package main

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

func init() { addAgentActions(agentCmd, agentSkillsCmd) }

func addAgentActions(agent, skills *cobra.Command) {
	order := &cobra.Command{Use: "runtime-order", Short: "Manage the ordered list of runtimes an agent falls back to"}
	agent.AddCommand(order)
	addAction(order, "get <agent-id>", "Show an agent's runtime order", 1, requestAction(http.MethodGet, "/api/agents/%s/runtime-order", ""))
	set := addRemovalAction(order, "set <agent-id>", "Replace or clear an agent's runtime order", 1, runAgentRuntimeOrderSet)
	set.Flags().StringSlice("runtime-ids", nil, "Runtime IDs, first choice first; must include the runtime in use")
	set.Flags().Bool("clear", false, "Remove the whole order and the settings saved with it")

	addRemovalAction(agent, "cancel-tasks <agent-id>", "Cancel every queued and running task of an agent", 1,
		func(cmd *cobra.Command, args []string) error {
			if err := confirmRemoval(cmd, fmt.Sprintf("Cancel all tasks of agent %s?", args[0])); err != nil {
				return err
			}
			return oneRequest(cmd, http.MethodPost, apiPath("/api/agents/%s/cancel-tasks", args...), nil, "Tasks canceled.")
		})

	for _, verb := range []string{"enable", "disable"} {
		addAction(skills, verb+" <agent-id> <skill-id>", strings.ToUpper(verb[:1])+verb[1:]+" an assigned skill without removing it", 2,
			func(cmd *cobra.Command, args []string) error {
				return oneRequest(cmd, http.MethodPut, apiPath("/api/agents/%s/skills/%s/enabled", args...),
					map[string]bool{"enabled": verb == "enable"}, "")
			})
	}
}

// Every entry keeps the settings the server already has for it; a runtime new
// to the list starts with default settings.
func runAgentRuntimeOrderSet(cmd *cobra.Command, args []string) error {
	clear, _ := cmd.Flags().GetBool("clear")
	ids, _ := cmd.Flags().GetStringSlice("runtime-ids")
	// Clearing deletes saved settings, so an empty or blank value never means it.
	if clear == cmd.Flags().Changed("runtime-ids") || (!clear && len(ids) == 0) {
		return fmt.Errorf("pass either --runtime-ids (comma-separated) or --clear")
	}
	entries := []map[string]any{}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id == "" {
			return fmt.Errorf("--runtime-ids has an empty entry")
		}
		entries = append(entries, map[string]any{"runtime_id": id, "keep_settings": true})
	}
	if clear {
		if err := confirmRemoval(cmd, fmt.Sprintf("Clear the runtime order of agent %s and its saved settings?", args[0])); err != nil {
			return err
		}
	}
	return oneRequest(cmd, http.MethodPut, apiPath("/api/agents/%s/runtime-order", args...), map[string]any{"entries": entries}, "")
}
