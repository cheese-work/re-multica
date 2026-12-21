package main

import (
	"errors"

	"github.com/spf13/cobra"
)

func addAgentProposeUpdateFlags(cmd *cobra.Command) {
	for _, name := range []string{"runtime-id", "model", "thinking-level", "service-tier", "custom-args", "reason", "request-key", "output"} {
		cmd.Flags().String(name, "", "")
	}
}

// runAgentProposeUpdate is not implemented yet (RC-286 red step).
func runAgentProposeUpdate(cmd *cobra.Command, args []string) error {
	return errors.New("not implemented")
}
