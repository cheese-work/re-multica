package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

var issueStrandedCmd = &cobra.Command{
	Use:   "stranded",
	Short: "List wait-status issues that nothing will wake",
	Long: `List issues parked in a wait status (blocked, pilot_accept or merged by
default) that nothing will wake: no open blocker, no wakeup that can still
fire, no pending run, and no activity for the idle window (6h by default).

The command only reads. It starts no run and changes no issue, so a scheduler
or a daily digest can call it on a timer.

Examples:
  multica issue stranded
  multica issue stranded --idle 24h --status blocked --output json`,
	Args: exactArgs(0),
	RunE: runIssueStranded,
}

func init() {
	issueStrandedCmd.Flags().String("idle", "", "Minimum time without activity, as a Go duration (default 6h)")
	issueStrandedCmd.Flags().StringSlice("status", nil, "Wait status keys to check (repeatable or comma-separated; default blocked,pilot_accept,merged)")
	issueStrandedCmd.Flags().String("output", "table", "Output format: table or json")
	issueCmd.AddCommand(issueStrandedCmd)
}

func runIssueStranded(cmd *cobra.Command, _ []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	params := url.Values{}
	if idle, _ := cmd.Flags().GetString("idle"); idle != "" {
		params.Set("idle", idle)
	}
	if statuses, _ := cmd.Flags().GetStringSlice("status"); len(statuses) > 0 {
		params.Set("status", strings.Join(statuses, ","))
	}
	path := "/api/issues/stranded"
	if len(params) > 0 {
		path += "?" + params.Encode()
	}

	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var result struct {
		Issues []map[string]any `json:"issues"`
	}
	if err := client.GetJSON(ctx, path, &result); err != nil {
		return fmt.Errorf("list stranded issues: %w", err)
	}

	if output, _ := cmd.Flags().GetString("output"); output == "json" {
		return cli.PrintJSON(os.Stdout, result.Issues)
	}
	rows := make([][]string, len(result.Issues))
	for i, issue := range result.Issues {
		rows[i] = []string{strVal(issue, "identifier"), strVal(issue, "status"), strVal(issue, "idle_since"), strVal(issue, "title"), strings.Join(existingStringSlice(issue, "reasons"), ", ")}
	}
	cli.PrintTable(os.Stdout, []string{"ISSUE", "STATUS", "IDLE SINCE", "TITLE", "REASONS"}, rows)
	return nil
}
