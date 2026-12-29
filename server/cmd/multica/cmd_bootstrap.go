package main

import (
	"errors"
	"os/exec"

	"github.com/spf13/cobra"
)

func newBootstrapCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "bootstrap",
		GroupID: groupAdditional,
		Short:   "Check, apply, or undo shared agent configuration",
		Long:    "Run the locally installed multica-agent-bootstrap plugin from PATH. Use the plugin supplied by your configuration maintainer.",
		Args:    cobra.NoArgs,
		RunE:    runBootstrap,
	}
	cmd.Flags().Bool("check", false, "Report configuration drift without applying changes")
	cmd.Flags().Bool("undo", false, "Restore the last changes")
	cmd.Flags().Bool("force", false, "Allow replacement of locally edited entries")
	cmd.MarkFlagsMutuallyExclusive("check", "undo")
	cmd.MarkFlagsMutuallyExclusive("check", "force")
	return cmd
}

func runBootstrap(cmd *cobra.Command, args []string) error {
	if err := requireHumanLocalCommand("bootstrap"); err != nil {
		return err
	}
	for _, name := range []string{"check", "undo", "force"} {
		if enabled, _ := cmd.Flags().GetBool(name); enabled {
			args = append(args, "--"+name)
		}
	}
	child := exec.CommandContext(cmd.Context(), "multica-agent-bootstrap", args...)
	child.Stdin, child.Stdout, child.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
	var exitErr *exec.ExitError
	if err := child.Run(); errors.As(err, &exitErr) {
		return &childExitError{code: exitErr.ExitCode()}
	} else if errors.Is(err, exec.ErrNotFound) {
		return errors.New("install the multica-agent-bootstrap plugin from your configuration maintainer and put it on PATH")
	} else {
		return err
	}
}
