package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

func init() {
	cmd := &cobra.Command{
		Use: "deployment", Short: "Show the latest live commit per repository",
		Args:    cobra.NoArgs,
		GroupID: groupCore,
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, err := repoCommandClient(cmd)
			if err != nil {
				return err
			}
			var rows []struct {
				Owner  string  `json:"repo_owner"`
				Repo   string  `json:"repo_name"`
				SHA    *string `json:"sha"`
				Since  *string `json:"deployed_at"`
				Source string  `json:"source"`
			}
			if err := client.GetJSON(cmd.Context(), "/api/deployments", &rows); err != nil {
				return err
			}
			output, _ := cmd.Flags().GetString("output")
			if output == "json" {
				return cli.PrintJSON(os.Stdout, rows)
			}
			table := [][]string{}
			for _, r := range rows {
				sha, since := "unknown", "unknown"
				if r.SHA != nil {
					sha = *r.SHA
				}
				if r.Since != nil {
					since = *r.Since
				}
				table = append(table, []string{r.Owner + "/" + r.Repo, sha, since, r.Source})
				if r.Source == "unknown" {
					fmt.Fprintln(cmd.ErrOrStderr(), "Warning: "+strings.Join([]string{r.Owner, r.Repo}, "/")+" has a delivery wait but no recorded live deployment")
				}
			}
			cli.PrintTable(os.Stdout, []string{"REPOSITORY", "LIVE SHA", "SINCE", "SOURCE"}, table)
			return nil
		},
	}
	cmd.Flags().String("output", "table", "Output format: table or json")
	rootCmd.AddCommand(cmd)
}
