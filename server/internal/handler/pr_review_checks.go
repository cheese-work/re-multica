package handler

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type reviewCheck struct {
	Name  string `json:"context"`
	AppID int64  `json:"integration_id"`
}

func isReviewInput(name string) bool {
	return name != agentreview.Context && name != "no-hold"
}

type liveReviewPR struct {
	Head      struct{ SHA string }
	Base      struct{ Ref string }
	State     string
	Body      string
	Mergeable *bool
	Labels    []struct{ Name string }
}

func (h *Handler) liveReviewCI(ctx context.Context, pr db.GithubPullRequest) (liveReviewPR, bool, error) {
	var live liveReviewPR
	if !h.PRRefresh.Enabled() {
		return live, false, errors.New("GitHub checks are unavailable")
	}
	client := h.PRRefresh.Client()
	repo := fmt.Sprintf("/repos/%s/%s", url.PathEscape(pr.RepoOwner), url.PathEscape(pr.RepoName))
	path := fmt.Sprintf("%s/pulls/%d", repo, pr.PrNumber)
	if err := client.GetFreshJSON(ctx, pr.InstallationID, path, &live); err != nil {
		return live, false, err
	}
	if live.Head.SHA != pr.HeadSha || live.State != "open" || live.Base.Ref == "" || live.Mergeable == nil || !*live.Mergeable {
		return live, false, nil
	}
	required, err := requiredReviewChecks(ctx, client, pr.InstallationID, repo, live.Base.Ref)
	if err != nil {
		return live, false, err
	}
	// Fetch again after reading policy. A check rerun or push can invalidate
	// the stored result while review history and branch rules are being read.
	fresh, err := ghsnapshot.FetchPRSnapshot(ctx, client, pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber)
	return live, err == nil && fresh.HeadSHA == pr.HeadSha && fresh.Mergeable == "MERGEABLE" &&
		greenCIForReview(fresh.Contexts, required), err
}

func requiredReviewChecks(ctx context.Context, client *ghsnapshot.Client, installationID int64, repo, branch string) ([]reviewCheck, error) {
	escaped := url.PathEscape(branch)
	var rules []struct {
		Type       string
		Parameters struct {
			Checks []reviewCheck `json:"required_status_checks"`
		}
	}
	if err := client.GetFreshJSON(ctx, installationID, repo+"/rules/branches/"+escaped, &rules); err != nil || rules == nil {
		return nil, errors.Join(errors.New("required branch rules unavailable"), err)
	}
	var protection struct {
		Protection *struct {
			Required struct {
				Contexts []string
			} `json:"required_status_checks"`
		}
	}
	if err := client.GetFreshJSON(ctx, installationID, repo+"/branches/"+escaped, &protection); err != nil || protection.Protection == nil {
		return nil, errors.Join(errors.New("branch protection unavailable"), err)
	}
	var checks []reviewCheck
	for _, rule := range rules {
		if rule.Type == "required_status_checks" {
			checks = append(checks, rule.Parameters.Checks...)
		}
	}
	for _, name := range protection.Protection.Required.Contexts {
		checks = append(checks, reviewCheck{Name: name})
	}
	return slices.DeleteFunc(checks, func(check reviewCheck) bool { return !isReviewInput(check.Name) }), nil
}

func greenCIForReview(checks []ghsnapshot.CheckContext, required []reviewCheck) bool {
	if len(required) != 0 {
		for _, check := range required {
			found := false
			for _, observed := range checks {
				if observed.Name != check.Name || (check.AppID > 0 && check.AppID != observed.AppID) {
					continue
				}
				if !passingReviewCheck(observed) {
					return false
				}
				found = true
			}
			if !found {
				return false
			}
		}
		return true
	}
	hasCI := false
	for _, check := range checks {
		if !isReviewInput(check.Name) {
			continue
		}
		if !passingReviewCheck(check) {
			return false
		}
		hasCI = true
	}
	return hasCI
}

func passingReviewCheck(check ghsnapshot.CheckContext) bool {
	return check.Status == "completed" && (check.Conclusion == "success" ||
		check.Conclusion == "neutral" || check.Conclusion == "skipped")
}
