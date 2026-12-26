package main

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

// URLs include deep links; bare owner/repo references also occur in briefs.
var issueRepoPattern = regexp.MustCompile("(?i)https?://[^\\s<>\"`]+|[a-z0-9_.-]+(?:/[a-z0-9_.-]+)+")

func warnIssueRepos(ctx context.Context, client *cli.APIClient, cmd *cobra.Command, description string) {
	repos := make(map[string]bool)
	for _, match := range issueRepoPattern.FindAllString(description, -1) {
		repo := normalizeGHRepoSpec(strings.TrimRight(match, ".,;:!?)\"\x60"))
		if repo != "" {
			repos[repo] = false
		}
	}
	if len(repos) == 0 {
		return
	}
	if err := findIssueRepoProjects(ctx, client, repos); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: could not check repository project links: %v\n", err)
		return
	}
	for repo, attached := range repos {
		if !attached {
			fmt.Fprintf(cmd.ErrOrStderr(), "Warning: repository %s is attached to no visible project. Create one with: multica project create --title <name> --repo %s\n", repo, repo)
		}
	}
}

func findIssueRepoProjects(ctx context.Context, client *cli.APIClient, repos map[string]bool) error {
	for offset := 0; ; {
		params := url.Values{"workspace_id": {client.WorkspaceID}, "include_archived": {"true"}, "limit": {"200"}, "offset": {fmt.Sprint(offset)}}
		var page struct {
			Projects []struct {
				ID string `json:"id"`
			} `json:"projects"`
			HasMore bool `json:"has_more"`
		}
		if err := client.GetJSON(ctx, "/api/projects?"+params.Encode(), &page); err != nil {
			return err
		}
		for _, project := range page.Projects {
			var result struct {
				Resources []struct {
					Type string `json:"resource_type"`
					Ref  struct {
						URL string `json:"url"`
					} `json:"resource_ref"`
				} `json:"resources"`
			}
			if err := client.GetJSON(ctx, "/api/projects/"+project.ID+"/resources", &result); err != nil {
				return err
			}
			for _, resource := range result.Resources {
				if resource.Type == "github_repo" {
					repo := normalizeGHRepoSpec(resource.Ref.URL)
					if _, wanted := repos[repo]; wanted {
						repos[repo] = true
					}
				}
			}
		}
		if !page.HasMore {
			return nil
		}
		if len(page.Projects) == 0 {
			return fmt.Errorf("project pagination did not advance")
		}
		offset += len(page.Projects)
	}
}
