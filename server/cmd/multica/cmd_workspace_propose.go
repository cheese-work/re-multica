package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

var workspaceProposeSettingsCmd = &cobra.Command{
	Use:   "propose-settings",
	Short: "Propose a workspace settings patch for a person to review",
	Long: "Records a pending workspace settings patch with its before/after diff, bound to the agent run's source " +
		"comment or chat message. Changes no setting. A null value proposes removing the key; a retry returns the saved one.",
	Args: exactArgs(0),
	RunE: runWorkspaceProposeSettings,
}

func init() {
	workspaceCmd.AddCommand(workspaceProposeSettingsCmd)
	f := workspaceProposeSettingsCmd.Flags()
	f.String("patch", "", `Settings to change as a JSON object, such as '{"github_enabled":false}' (required)`)
	f.String("reason", "", "Why the change is needed (required, at most 500 characters)")
	f.String("request-key", "", "Idempotency key; defaults to a digest of the proposal")
	f.String("output", "json", "Output format: json or table")
}

func runWorkspaceProposeSettings(cmd *cobra.Command, _ []string) error {
	raw, _ := cmd.Flags().GetString("patch")
	if trimmed := bytes.TrimSpace([]byte(raw)); !json.Valid(trimmed) || len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf(`--patch must be a JSON object, such as '{"github_enabled":false}'`)
	}
	body := map[string]any{"patch": json.RawMessage(raw)}
	body["reason"], _ = cmd.Flags().GetString("reason")
	if key, _ := cmd.Flags().GetString("request-key"); key != "" {
		body["request_key"] = key
	}
	wsID, err := requireWorkspaceID(cmd)
	if err != nil {
		return err
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var out json.RawMessage
	if err := client.PostJSON(ctx, "/api/workspaces/"+url.PathEscape(wsID)+"/settings-proposals", body, &out); err != nil {
		return fmt.Errorf("propose workspace settings: %w", err)
	}
	if output, _ := cmd.Flags().GetString("output"); output == "table" {
		var row map[string]any
		_ = json.Unmarshal(out, &row)
		cli.PrintTable(os.Stdout, []string{"ID", "STATUS", "SOURCE"}, [][]string{{fmt.Sprint(row["id"]), fmt.Sprint(row["status"]), fmt.Sprint(row["source_kind"], " ", row["source_id"])}})
		return nil
	}
	return cli.PrintJSON(os.Stdout, out)
}
