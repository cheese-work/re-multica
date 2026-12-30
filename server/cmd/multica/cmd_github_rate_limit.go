package main

import (
	"fmt"
	"strconv"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/spf13/cobra"
)

type githubRateLimitResponse struct {
	Configured    bool `json:"configured"`
	Installations []struct {
		AccountLogin string                 `json:"account_login"`
		Quota        *ghsnapshot.RateStatus `json:"quota"`
		GraphQL      *ghsnapshot.RateStatus `json:"graphql,omitempty"`
	} `json:"installations"`
	Callers []ghsnapshot.CallerStat `json:"callers"`
}

var githubCmd = &cobra.Command{Use: "github", Short: "Inspect GitHub integration"}

func init() {
	rate := &cobra.Command{
		Use: "rate-limit", Short: "Show GitHub App quota and top API callers",
		Long: "Show the last observed GitHub App quota for this workspace and API caller counts since server startup. The server refreshes each installation's quota at most once every 30 seconds.",
		Args: exactArgs(0), RunE: runGitHubRateLimit,
	}
	rate.Flags().String("output", "table", "Output format: table or json")
	githubCmd.AddCommand(rate)
}

func runGitHubRateLimit(cmd *cobra.Command, _ []string) error {
	output, _ := cmd.Flags().GetString("output")
	if output != "table" && output != "json" {
		return fmt.Errorf("invalid output format %q (use table or json)", output)
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(cmd.Context())
	defer cancel()
	var report githubRateLimitResponse
	if err := client.GetJSON(ctx, "/api/github/rate-limit", &report); err != nil {
		return err
	}
	w := cmd.OutOrStdout()
	if output == "json" {
		return cli.PrintJSON(w, report)
	}
	if !report.Configured {
		fmt.Fprintln(w, "GitHub App is not configured on this server")
		return nil
	}
	rows := make([][]string, 0, len(report.Installations))
	for _, in := range report.Installations {
		for _, bucket := range []struct {
			name  string
			quota *ghsnapshot.RateStatus
		}{
			{"core", in.Quota}, {"graphql", in.GraphQL},
		} {
			q := bucket.quota
			if q == nil {
				rows = append(rows, []string{in.AccountLogin, bucket.name, "no observation", "-", "-", "-", "-"})
				continue
			}
			rows = append(rows, []string{in.AccountLogin, bucket.name, fmt.Sprintf("%d/%d", q.Remaining, q.Limit),
				q.ResetAt.UTC().Format(time.RFC3339), q.ObservedAt.UTC().Format(time.RFC3339), strconv.Itoa(q.Floor), strconv.FormatBool(q.Throttled)})
		}
	}
	cli.PrintTable(w, []string{"ACCOUNT", "RESOURCE", "REMAINING", "RESET", "OBSERVED", "FLOOR", "THROTTLED"}, rows)
	callers := make([][]string, 0, len(report.Callers))
	for _, c := range report.Callers {
		callers = append(callers, []string{c.Class, strconv.FormatInt(c.Network, 10), strconv.FormatInt(c.NotModified, 10),
			strconv.FormatInt(c.Deduped, 10), strconv.FormatInt(c.Admitted, 10), strconv.FormatInt(c.Shed, 10)})
	}
	if len(callers) > 0 {
		fmt.Fprintln(w)
		cli.PrintTable(w, []string{"CALLER", "NETWORK", "304", "DEDUPED", "ADMITTED", "SHED"}, callers)
	}
	return nil
}
