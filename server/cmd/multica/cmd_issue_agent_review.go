package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

var issueRecordPassCmd = &cobra.Command{
	Use:   "record-pass <issue-id> <pull-request-id>",
	Short: "Record this reviewer run's exact-head PASS for a linked pull request",
	Long:  "Record a PASS with this run's task token. Requires the agent-review feature flag. Use the mirrored pull request ID from issue pull-requests. Labels must match the reviewed label set; repeat --label, or omit for an empty set.",
	Args:  exactArgs(2),
	RunE:  runIssueRecordPass,
}

func init() {
	f := issueRecordPassCmd.Flags()
	f.String("head-sha", "", "Full reviewed head SHA (required)")
	f.String("base-sha", "", "Full reviewed base SHA (required)")
	f.String("verdict", "PASS", "Review verdict (PASS or CHANGES; CHANGES is supported for board review)")
	f.StringArray("label", nil, "Reviewed label; repeat for each label")
	f.String("same-lab-clean-session-reason", "", "Why another lab is unavailable; requires a daemon-confirmed fresh session")
	for _, name := range []string{"head-sha", "base-sha"} {
		_ = issueRecordPassCmd.MarkFlagRequired(name)
	}
	issuePullRequestsCmd.AddCommand(issueRecordPassCmd)
}

func runIssueRecordPass(cmd *cobra.Command, args []string) error {
	if !uuidRegexp.MatchString(args[1]) {
		return fmt.Errorf("pull-request-id must be the mirrored PR UUID from issue pull-requests")
	}
	head, _ := cmd.Flags().GetString("head-sha")
	base, _ := cmd.Flags().GetString("base-sha")
	for _, sha := range []string{head, base} {
		if len(sha) != 40 || strings.Trim(sha, "0123456789abcdef") != "" {
			return fmt.Errorf("head-sha and base-sha must be full lowercase commit SHAs")
		}
	}
	labels, _ := cmd.Flags().GetStringArray("label")
	if labels == nil {
		labels = []string{}
	}
	reason, _ := cmd.Flags().GetString("same-lab-clean-session-reason")
	verdict, _ := cmd.Flags().GetString("verdict")
	if verdict != "PASS" && verdict != "CHANGES" {
		return fmt.Errorf("verdict must be PASS or CHANGES")
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	issue, err := resolveIssueRef(ctx, client, args[0])
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}
	var result map[string]any
	path := issuePullRequestsPath(issue.ID) + "/" + url.PathEscape(args[1]) + "/agent-review-pass"
	body := map[string]any{"head_sha": head, "base_sha": base, "labels": labels, "same_lab_clean_session_reason": reason}
	if verdict != "PASS" {
		body["verdict"] = verdict
	}
	if err := client.PostJSON(ctx, path, body, &result); err != nil {
		return fmt.Errorf("record review %s: %w", verdict, err)
	}
	return cli.PrintJSON(os.Stdout, result)
}
