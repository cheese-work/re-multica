package main

import (
	"context"
	"fmt"
	"net/url"
	"os"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

func init() {
	cmd := &cobra.Command{Use: "refusals <issue-id>", Short: "List refused question cards without posting comments (100 per page)", Args: exactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		client, err := newAPIClient(cmd)
		if err != nil {
			return err
		}
		ctx, cancel := cli.APIContext(context.Background())
		defer cancel()
		issue, err := resolveIssuePathRef(ctx, client, args[0])
		if err != nil {
			return fmt.Errorf("resolve issue: %w", err)
		}
		after, _ := cmd.Flags().GetString("after")
		var result map[string]any
		if err := client.GetJSON(ctx, "/api/issues/"+issue.ID+"/question-refusals?after="+url.QueryEscape(after), &result); err != nil {
			return fmt.Errorf("list refusals: %w", err)
		}
		return cli.PrintJSON(os.Stdout, result)
	}}
	cmd.Flags().String("output", "json", "Output format: json")
	cmd.Flags().String("after", "", "Last refusal ID from the previous page; repeat until refusals is empty")
	issueQuestionCmd.AddCommand(cmd)
}
