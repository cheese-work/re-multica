package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

var agentProposeUpdateCmd = &cobra.Command{
	Use:   "propose-update <agent-id>",
	Short: "Propose an agent settings change for a person to review",
	Long: "Records a pending runtime, model, thinking level, service tier or custom_args " +
		"change for an agent. Only an agent run can propose; the proposal is bound to the " +
		"run's source comment or chat message and changes no setting. Omit a flag to keep " +
		"the value, pass \"\" to clear model, thinking level or service tier, and " +
		"--custom-args '[]' to clear arguments. Repeating the same proposal returns the " +
		"saved one. The task-local MCP tool propose_agent_update takes the same fields.",
	Args: exactArgs(1),
	RunE: runAgentProposeUpdate,
}

func init() {
	agentCmd.AddCommand(agentProposeUpdateCmd)
	addAgentProposeUpdateFlags(agentProposeUpdateCmd)
}

func addAgentProposeUpdateFlags(cmd *cobra.Command) {
	cmd.Flags().String("runtime-id", "", "Runtime to move the agent to")
	cmd.Flags().String("model", "", `Model to use; "" clears it`)
	cmd.Flags().String("thinking-level", "", `Thinking level to use; "" clears it`)
	cmd.Flags().String("service-tier", "", `Service tier to use; "" clears it`)
	cmd.Flags().String("custom-args", "", "Custom arguments as a JSON array; only '[]' (clear) is accepted")
	cmd.Flags().String("reason", "", "Why the change is needed (required, at most 500 characters)")
	cmd.Flags().String("request-key", "", "Idempotency key; defaults to a digest of the proposal")
	cmd.Flags().String("output", "json", "Output format: json or table")
}

func runAgentProposeUpdate(cmd *cobra.Command, args []string) error {
	var p cli.AgentConfigProposal
	for flag, field := range map[string]**string{"runtime-id": &p.RuntimeID, "model": &p.Model,
		"thinking-level": &p.ThinkingLevel, "service-tier": &p.ServiceTier} {
		if cmd.Flags().Changed(flag) {
			value, _ := cmd.Flags().GetString(flag)
			*field = &value
		}
	}
	if cmd.Flags().Changed("custom-args") {
		raw, _ := cmd.Flags().GetString("custom-args")
		var list []string
		if err := json.Unmarshal([]byte(raw), &list); err != nil || list == nil {
			return fmt.Errorf("--custom-args must be a JSON array of strings, such as '[]'")
		}
		p.CustomArgs = &list
	}
	p.Reason, _ = cmd.Flags().GetString("reason")
	p.RequestKey, _ = cmd.Flags().GetString("request-key")

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	out, err := cli.ProposeAgentUpdate(ctx, client, args[0], p)
	if err != nil {
		return fmt.Errorf("propose agent update: %w", err)
	}
	if output, _ := cmd.Flags().GetString("output"); output == "table" {
		var row struct {
			ID         string `json:"id"`
			Status     string `json:"status"`
			SourceKind string `json:"source_kind"`
			SourceID   string `json:"source_id"`
		}
		_ = json.Unmarshal(out, &row)
		cli.PrintTable(os.Stdout, []string{"ID", "STATUS", "SOURCE"}, [][]string{{row.ID, row.Status, row.SourceKind + " " + row.SourceID}})
		return nil
	}
	return cli.PrintJSON(os.Stdout, out)
}
