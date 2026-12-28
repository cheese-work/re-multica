package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"

	"github.com/spf13/cobra"
)

const dashboardPath = "/api/dashboard/page"

var dashboardCmd = &cobra.Command{
	Use:   "dashboard",
	Short: "Work with the workspace dashboard page",
}

var dashboardGetCmd = &cobra.Command{
	Use:   "get",
	Short: "Show the saved dashboard page",
	RunE:  runDashboardGet,
}

var dashboardSetCmd = &cobra.Command{
	Use:   "set",
	Short: "Replace the dashboard page with an A2UI Express program",
	Example: `multica dashboard set --file page.a2ui
root = Column([Number("USD per merged PR", "delivery.usd_per_merged_pr")])`,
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
	return sendAPIResponse(cmd, client, http.MethodGet, dashboardPath, nil)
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
	body, err := json.Marshal(map[string]string{"source": string(source)})
	if err != nil {
		return err
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	return sendAPIResponse(cmd, client, http.MethodPut, dashboardPath, body)
}
