package main

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/cli"
)

type boardReview struct {
	State      string
	ReviewedAt time.Time `json:"reviewed_at"`
	Labels     []string
}

func checkBoardReview(getenv func(string) string, repo string, pr readyPR) error {
	issue := getenv("MULTICA_ISSUE_ID")
	if issue == "" {
		issue = getenv("MULTICA_ISSUE_IDENTIFIER")
	}
	client, err := newAPIClient(rootCmd)
	if err != nil || issue == "" {
		return errors.New("Multica requires access to the linked issue's board review")
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	query := url.Values{"repo": {repo}, "number": {strconv.Itoa(pr.Number)}, "head": {pr.HeadRefOid}, "base": {pr.BaseRefOid}}
	var review boardReview
	if err := client.GetJSON(ctx, issuePullRequestsPath(issue)+"/board-review?"+query.Encode(), &review); err != nil || !review.current(pr) {
		return errors.New("Multica requires a current independent PASS on the linked issue")
	}
	return nil
}

func (r boardReview) current(pr readyPR) bool {
	if r.State != agentreview.StateSuccess || r.ReviewedAt.IsZero() || r.Labels == nil || pr.TimelineItems.Nodes == nil || !pr.Labels.complete() {
		return false
	}
	for _, event := range pr.TimelineItems.Nodes {
		if event.CreatedAt.IsZero() || !r.ReviewedAt.Truncate(time.Second).After(event.CreatedAt) {
			return false
		}
	}
	labels := make([]string, 0, len(pr.Labels.Nodes))
	for _, label := range pr.Labels.Nodes {
		labels = append(labels, label.Name)
	}
	reviewed := slices.Clone(r.Labels)
	slices.Sort(labels)
	slices.Sort(reviewed)
	return slices.Equal(labels, reviewed)
}
