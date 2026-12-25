//go:build unix

package main

import (
	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/daemon/updatetx"
)

// A managed unit runs this as ExecStartPre from a pinned copy of the binary.
func init() {
	var journal, live string
	cmd := &cobra.Command{
		Use: "update-guard", Hidden: true, Args: cobra.NoArgs, SilenceUsage: true,
		Short: "Refuse to start a managed daemon the update journal does not allow",
		RunE:  func(*cobra.Command, []string) error { return updatetx.Guard(journal, live) },
	}
	cmd.Flags().StringVar(&journal, "journal", "", "update journal directory")
	cmd.Flags().StringVar(&live, "live", "", "binary the unit starts")
	_ = cmd.MarkFlagRequired("journal")
	_ = cmd.MarkFlagRequired("live")
	daemonCmd.AddCommand(cmd)
}
