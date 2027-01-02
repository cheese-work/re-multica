package main

import (
	"encoding/json"
	"net/http"
	"os"

	"github.com/spf13/cobra"
)

func init() {
	const endpoint = "/api/dashboard/page"
	dashboard := &cobra.Command{Use: "dashboard", GroupID: groupCore, Short: "Manage saved workspace cards"}
	get := &cobra.Command{
		Use: "get", Short: "Read the saved workspace dashboard", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			return sendAPIResponse(cmd, client, http.MethodGet, endpoint, nil)
		},
	}
	var sourcePath string
	set := &cobra.Command{
		Use: "set", Short: "Save a workspace dashboard from an A2UI Express file", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			program, err := os.ReadFile(sourcePath)
			if err != nil {
				return err
			}
			payload, err := json.Marshal(map[string]string{"source": string(program)})
			if err != nil {
				return err
			}
			client, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			return sendAPIResponse(cmd, client, http.MethodPut, endpoint, payload)
		},
	}
	set.Flags().StringVar(&sourcePath, "file", "", "A2UI Express source file")
	_ = set.MarkFlagRequired("file")
	dashboard.AddCommand(get, set)
	rootCmd.AddCommand(dashboard)
}
