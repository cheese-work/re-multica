package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

func init() {
	issueCmd.AddCommand(newIssueExperienceCardCmd())
}

func newIssueExperienceCardCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "experience-card <issue-id>",
		Short: "Read or save an issue's experience card",
		Args:  exactArgs(1),
		RunE:  runIssueExperienceCard,
	}
	cmd.Flags().String("file", "", "Save the experience card from this JSON file")
	return cmd
}

func runIssueExperienceCard(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	ref, err := resolveIssueRef(ctx, client, args[0])
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}
	path := "/api/issues/" + ref.ID + "/experience-card"
	var card json.RawMessage
	if cmd.Flags().Changed("file") {
		file, _ := cmd.Flags().GetString("file")
		raw, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("read experience card: %w", err)
		}
		if err := client.PutJSON(ctx, path, json.RawMessage(raw), &card); err != nil {
			return fmt.Errorf("save experience card: %w", err)
		}
	} else if err := client.GetJSON(ctx, path, &card); err != nil {
		return fmt.Errorf("read experience card: %w", err)
	}
	return cli.PrintJSON(cmd.OutOrStdout(), card)
}
