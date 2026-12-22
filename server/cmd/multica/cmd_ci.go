package main

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/ciguard"
)

var ciCmd = &cobra.Command{
	Use:     "ci",
	Short:   "Read CI output without spending tokens on it",
	GroupID: groupRuntime,
}

var ciTrimLogCmd = &cobra.Command{
	Use:     "trim-log",
	Short:   "Print a redacted, size-capped summary of the CI log on stdin",
	Example: "  gh run view <run-id> --log-failed | multica ci trim-log",
	Args:    cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		data, err := io.ReadAll(cmd.InOrStdin())
		if err != nil {
			return err
		}
		maxChars, _ := cmd.Flags().GetInt("max-chars")
		_, err = fmt.Fprintln(cmd.OutOrStdout(), ciguard.TrimLog(string(data), maxChars))
		return err
	},
}

func init() {
	ciTrimLogCmd.Flags().Int("max-chars", ciguard.DefaultMaxChars, "Longest summary to print, in characters")
	ciCmd.AddCommand(ciTrimLogCmd)
	rootCmd.AddCommand(ciCmd)
}
