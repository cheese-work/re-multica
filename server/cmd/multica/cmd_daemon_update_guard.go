//go:build unix

package main

import (
	"errors"
	"os"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/daemon/updatetx"
)

var execImage = syscall.Exec // a variable only for tests

// A managed unit runs this from a pinned copy of the binary: systemd as
// ExecStartPre, launchd, which has no such hook, with the daemon's command after
// "--", which the guard then becomes.
func init() {
	var journal, live string
	cmd := &cobra.Command{
		Use: "update-guard [-- <live> <arg>...]", Hidden: true, SilenceUsage: true,
		Short: "Refuse to start a managed daemon the update journal does not allow",
		RunE:  func(_ *cobra.Command, args []string) error { return guardStart(journal, live, args) },
	}
	cmd.Flags().StringVar(&journal, "journal", "", "update journal directory")
	cmd.Flags().StringVar(&live, "live", "", "binary the unit starts")
	_ = cmd.MarkFlagRequired("journal")
	_ = cmd.MarkFlagRequired("live")
	daemonCmd.AddCommand(cmd)
}

func guardStart(journal, live string, command []string) error {
	// Checked first: a refused command must not use up the single start.
	if len(command) > 0 && command[0] != live {
		return errors.New("update: the guard only starts the binary it checked")
	}
	if err := updatetx.Guard(journal, live); err != nil || len(command) == 0 {
		return err
	}
	return execImage(live, command, os.Environ())
}
