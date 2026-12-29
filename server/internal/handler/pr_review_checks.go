package handler

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
)

type reviewCheck struct {
	Name  string `json:"context"`
	AppID int64  `json:"integration_id"`
}

func isReviewInput(name string) bool {
	return name != agentreview.Context && name != "no-hold"
}

func (h *Handler) liveReviewCI(ctx context.Context, installation int64, owner, name string, number int32, head string) (*ghsnapshot.PRSnapshot, bool, error) {
	if !h.PRRefresh.Enabled() {
		return nil, false, errors.New("GitHub checks are unavailable")
	}
	client := h.PRRefresh.Client()
	snapshot, err := ghsnapshot.FetchPRSnapshot(ctx, client, installation, owner, name, number)
	if err != nil || snapshot.HeadSHA != head || snapshot.BaseRef == "" || snapshot.Mergeable != "MERGEABLE" ||
		snapshot.Lifecycle == nil || (snapshot.Lifecycle.State != "open" && snapshot.Lifecycle.State != "draft") {
		return snapshot, false, err
	}
	repo := fmt.Sprintf("/repos/%s/%s", url.PathEscape(owner), url.PathEscape(name))
	required, err := requiredReviewChecks(ctx, client, installation, repo, snapshot.BaseRef)
	return snapshot, err == nil && greenCIForReview(snapshot.Contexts, required), err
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
	if len(required) == 0 {
		for _, check := range checks {
			if isReviewInput(check.Name) {
				required = append(required, reviewCheck{Name: check.Name})
			}
		}
	}
	for _, check := range required {
		found := false
		for _, observed := range checks {
			if observed.Name == check.Name && (check.AppID <= 0 || check.AppID == observed.AppID) {
				if !passingReviewCheck(observed) {
					return false
				}
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return len(required) != 0
}

func passingReviewCheck(check ghsnapshot.CheckContext) bool {
	return check.Status == "completed" && (check.Conclusion == "success" ||
		check.Conclusion == "neutral" || check.Conclusion == "skipped")
}
