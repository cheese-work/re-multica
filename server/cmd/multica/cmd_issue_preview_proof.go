package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

var issuePreviewProofCmd = &cobra.Command{
	Use:   "preview-proof",
	Short: "Record and list preview interaction proofs",
}

var issuePreviewProofAddCmd = &cobra.Command{
	Use:   "add <issue-id>",
	Short: "Record that you operated a pull request preview at its current head",
	Long: `Record that you operated a preview of a linked, open pull request at its
current head. The server records the writer and time; a record cannot be changed
or deleted. At least one attachment must be a video.

--steps-file is a JSON array:
  [{"action": "click Save", "expected": "toast", "observed": "toast", "passed": true}]`,
	Args: exactArgs(1),
	RunE: runIssuePreviewProofAdd,
}

var issuePreviewProofListCmd = &cobra.Command{
	Use:   "list <issue-id>",
	Short: "List an issue's preview proofs",
	Args:  exactArgs(1),
	RunE:  runIssuePreviewProofList,
}

func init() {
	f := issuePreviewProofAddCmd.Flags()
	f.String("pull-request", "", "URL or ID of a pull request linked to the issue (required)")
	f.String("head-sha", "", "Full head commit SHA you tried (required)")
	f.String("preview-url", "", "Preview URL you operated (required)")
	f.String("steps-file", "", "JSON file with the steps (required)")
	f.StringArray("attachment-id", nil, "ID of an attachment on this issue; repeatable, at least one video (required)")
	for _, name := range []string{"pull-request", "head-sha", "preview-url", "steps-file", "attachment-id"} {
		_ = issuePreviewProofAddCmd.MarkFlagRequired(name)
	}
	issuePreviewProofAddCmd.Flags().String("output", "json", "Output format: table or json")
	issuePreviewProofListCmd.Flags().String("output", "table", "Output format: table or json")
	issuePreviewProofCmd.AddCommand(issuePreviewProofAddCmd, issuePreviewProofListCmd)
	issueCmd.AddCommand(issuePreviewProofCmd)
}

func runIssuePreviewProofAdd(cmd *cobra.Command, args []string) error {
	path, _ := cmd.Flags().GetString("steps-file")
	steps, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read --steps-file: %w", err)
	}
	if !json.Valid(steps) {
		return fmt.Errorf("--steps-file %s is not valid JSON", path)
	}
	pr, _ := cmd.Flags().GetString("pull-request")
	head, _ := cmd.Flags().GetString("head-sha")
	preview, _ := cmd.Flags().GetString("preview-url")
	attachments, _ := cmd.Flags().GetStringArray("attachment-id")
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	issueRef, err := resolveIssueRef(ctx, client, args[0])
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}
	var result map[string]any
	if err := client.PostJSON(ctx, previewProofsPath(issueRef.ID), map[string]any{
		"pull_request": pr, "head_sha": head, "preview_url": preview,
		"steps": json.RawMessage(steps), "attachment_ids": attachments,
	}, &result); err != nil {
		return fmt.Errorf("record preview proof: %w", err)
	}
	if output, _ := cmd.Flags().GetString("output"); output == "table" {
		printPreviewProofs([]any{result})
		return nil
	}
	return cli.PrintJSON(os.Stdout, result)
}

func runIssuePreviewProofList(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	issueRef, err := resolveIssuePathRef(ctx, client, args[0])
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}
	var result map[string]any
	if err := client.GetJSON(ctx, previewProofsPath(issueRef.ID), &result); err != nil {
		return fmt.Errorf("list preview proofs: %w", err)
	}
	if output, _ := cmd.Flags().GetString("output"); output == "json" {
		return cli.PrintJSON(os.Stdout, result)
	}
	proofs, _ := result["preview_proofs"].([]any)
	printPreviewProofs(proofs)
	return nil
}

func previewProofsPath(issueID string) string {
	return "/api/issues/" + url.PathEscape(issueID) + "/preview-proofs"
}

func printPreviewProofs(proofs []any) {
	rows := make([][]string, 0, len(proofs))
	for _, item := range proofs {
		p, _ := item.(map[string]any)
		steps, _ := p["steps"].([]any)
		passed := 0
		for _, s := range steps {
			if step, _ := s.(map[string]any); step["passed"] == true {
				passed++
			}
		}
		rows = append(rows, []string{
			strVal(p, "created_at"), strVal(p, "writer_type"), fmt.Sprintf("%.12s", strVal(p, "head_sha")),
			fmt.Sprintf("%d/%d", passed, len(steps)), strVal(p, "pull_request_url"),
		})
	}
	cli.PrintTable(os.Stdout, []string{"CREATED", "WRITER", "HEAD", "PASSED", "PULL REQUEST"}, rows)
}
