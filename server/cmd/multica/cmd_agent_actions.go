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
	addAction(order, "get <agent-id>", "Show an agent's runtime order", 1, getAction("/api/agents/%s/runtime-order"))
	set := addAction(order, "set <agent-id>", "Replace an agent's runtime order", 1, runAgentRuntimeOrderSet)
	set.Flags().StringSlice("runtime-ids", nil, "Runtime IDs, first choice first; must include the runtime in use (use --runtime-ids '' to clear)")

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
	if !cmd.Flags().Changed("runtime-ids") {
		return fmt.Errorf("--runtime-ids is required (comma-separated; use --runtime-ids '' to clear)")
	}
	ids, _ := cmd.Flags().GetStringSlice("runtime-ids")
	entries := []map[string]any{}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			entries = append(entries, map[string]any{"runtime_id": id, "keep_settings": true})
		}
	}
	return oneRequest(cmd, http.MethodPut, apiPath("/api/agents/%s/runtime-order", args...), map[string]any{"entries": entries}, "")
}
