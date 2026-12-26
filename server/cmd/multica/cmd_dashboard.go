package main

import (
	"context"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

var dashboardCmd = &cobra.Command{
	Use:   "dashboard",
	Short: "Work with the workspace dashboard page",
}

var dashboardGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Show the dashboard page and the current data of its cards",
	RunE:  runDashboardGet,
}

var dashboardSetCmd = &cobra.Command{
	Use:   "set",
	Short: "Replace the dashboard page with an A2UI Express program",
	Long: `Replace the workspace dashboard page with an A2UI Express program.

The page is root = Column([...]) of up to 20 cards, each Component("title", "query"):

  root = Column([
    Number("USD per merged PR", "delivery.usd_per_merged_pr"),
    Status("Quota pace, 7 days", "sub2api.quota_pace_7d")
  ])

Components: Number, Line, Bar, Table, Status.
Queries: delivery.{usd_per_merged_pr, usd_per_merged_pr_lower_bound,
runs_per_merged_pr, hours_start_to_merge, wasted_usd_pct,
reverted_or_reopened_pct, merged_prs} and
sub2api.{quota_used_5h, quota_used_7d, quota_pace_5h, quota_pace_7d}.`,
	RunE: runDashboardSet,
}

func init() {
	dashboardCmd.GroupID = groupCore
	dashboardCmd.AddCommand(dashboardGetCmd, dashboardSetCmd)
	dashboardSetCmd.Flags().String("file", "", "File with the A2UI Express program (required)")
	rootCmd.AddCommand(dashboardCmd)
}

func runDashboardGet(cmd *cobra.Command, _ []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var result map[string]any
	if err := client.GetJSON(ctx, "/api/dashboard/page", &result); err != nil {
		return fmt.Errorf("get dashboard: %w", err)
	}
	return cli.PrintJSON(os.Stdout, result)
}

func runDashboardSet(cmd *cobra.Command, _ []string) error {
	file, _ := cmd.Flags().GetString("file")
	if file == "" {
		return fmt.Errorf("--file is required")
	}
	source, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var result map[string]any
	if err := client.PutJSON(ctx, "/api/dashboard/page", map[string]string{"source": string(source)}, &result); err != nil {
		return fmt.Errorf("set dashboard: %w", err)
	}
	return cli.PrintJSON(os.Stdout, result)
}
