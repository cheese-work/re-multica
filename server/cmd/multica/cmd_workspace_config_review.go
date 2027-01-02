package main

import (
	"context"
	"fmt"
	"os"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

func init() {
	cmd := &cobra.Command{
		Use:   "config-review <proposal-id>",
		Short: "Read or record the verdict for this run's workspace settings review",
		Args:  exactArgs(1),
		RunE:  runWorkspaceConfigReview,
	}
	cmd.Flags().String("digest", "", "Exact digest returned by the review")
	cmd.Flags().String("decision", "", "Record pass or changes")
	workspaceCmd.AddCommand(cmd)
}

func runWorkspaceConfigReview(cmd *cobra.Command, args []string) error {
	if !uuidRegexp.MatchString(args[0]) {
		return fmt.Errorf("proposal-id must be a UUID")
	}
	digest, _ := cmd.Flags().GetString("digest")
	decision, _ := cmd.Flags().GetString("decision")
	if (digest == "") != (decision == "") || (decision != "" && decision != "pass" && decision != "changes") {
		return fmt.Errorf("provide --digest and --decision pass or changes together")
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ws, err := requireWorkspaceID(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var result map[string]any
	path := "/api/workspaces/" + ws + "/confirmations/" + args[0] + "/review"
	if decision == "" {
		err = client.GetJSON(ctx, path, &result)
	} else {
		err = client.PostJSON(ctx, path, map[string]string{"digest": digest, "decision": decision}, &result)
	}
	if err != nil {
		return err
	}
	return cli.PrintJSON(os.Stdout, result)
}
