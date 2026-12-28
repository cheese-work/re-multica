package main

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"
)

// URLs include deep links; bare owner/repo references also occur in briefs.
var issueRepoPattern = regexp.MustCompile("(?i)https?://[^\\s<>\"`]+|[a-z0-9_.-]+(?:/[a-z0-9_.-]+)+")

func warnIssueRepos(ctx context.Context, client *cli.APIClient, cmd *cobra.Command, description string) {
	repos := make(map[string]bool)
	explicit := make(map[string]bool)
	owners := make(map[string]bool)
	for _, match := range issueRepoPattern.FindAllString(description, -1) {
		repo := normalizeGHRepoSpec(strings.TrimRight(match, ".,;:!?)\"\x60"))
		if repo != "" {
			repos[repo] = false
			explicit[repo] = explicit[repo] || strings.Contains(match, "://")
		}
	}
	if len(repos) == 0 {
		return
	}
	// Advisory reads have a separate bounded budget; creation keeps its context.
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := findIssueRepoProjects(lookupCtx, client, repos, owners); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: could not check repository project links: %v\n", err)
		return
	}
	for repo, attached := range repos {
		if !attached && (explicit[repo] || owners[issueRepoOwner(repo)]) {
			fmt.Fprintf(cmd.ErrOrStderr(), "Warning: repository %s is attached to no visible project. Create one with: multica project create --title <name> --repo %s\n", repo, repo)
		}
	}
}

func findIssueRepoProjects(ctx context.Context, client *cli.APIClient, repos, owners map[string]bool) error {
	for offset := 0; ; {
		params := url.Values{"workspace_id": {client.WorkspaceID}, "include_archived": {"true"}, "limit": {"200"}, "offset": {fmt.Sprint(offset)}}
		var page struct {
			Projects []struct {
				ID            string `json:"id"`
				ResourceCount *int   `json:"resource_count"`
			} `json:"projects"`
			HasMore bool `json:"has_more"`
		}
		if err := client.GetJSON(ctx, "/api/projects?"+params.Encode(), &page); err != nil {
			return err
		}
		reposByProject := make([][]string, len(page.Projects))
		group, fetchCtx := errgroup.WithContext(ctx)
		group.SetLimit(5)
		for index, project := range page.Projects {
			// Older servers omit counts; unknown counts still need a lookup.
			if project.ResourceCount != nil && *project.ResourceCount == 0 {
				continue
			}
			group.Go(func() error {
				var result struct {
					Resources []struct {
						Type string `json:"resource_type"`
						Ref  struct {
							URL string `json:"url"`
						} `json:"resource_ref"`
					} `json:"resources"`
				}
				if err := client.GetJSON(fetchCtx, "/api/projects/"+project.ID+"/resources", &result); err != nil {
					return err
				}
				for _, resource := range result.Resources {
					if resource.Type == "github_repo" {
						if repo := normalizeGHRepoSpec(resource.Ref.URL); repo != "" {
							reposByProject[index] = append(reposByProject[index], repo)
						}
					}
				}
				return nil
			})
		}
		if err := group.Wait(); err != nil {
			return err
		}
		// Merge only after readers finish; the shared maps stay single-writer.
		for _, projectRepos := range reposByProject {
			for _, repo := range projectRepos {
				owners[issueRepoOwner(repo)] = true
				if _, wanted := repos[repo]; wanted {
					repos[repo] = true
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

func issueRepoOwner(repo string) string {
	return strings.Split(strings.TrimPrefix(repo, "https://github.com/"), "/")[0]
}
