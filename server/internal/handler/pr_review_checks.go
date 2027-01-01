package handler

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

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

func (h *Handler) liveReviewCI(ctx context.Context, installation int64, owner, name string, number int32, head string) (*ghsnapshot.PRSnapshot, bool, error) {
	snapshot, ready, _, err := fetchLiveReviewCI(ctx, h.PRRefresh, installation, owner, name, number, head)
	return snapshot, ready, err
}

func fetchLiveReviewCI(ctx context.Context, refresh *ghsnapshot.Manager, installation int64, owner, name string, number int32, head string) (*ghsnapshot.PRSnapshot, bool, bool, error) {
	if !refresh.Enabled() {
		return nil, false, false, errors.New("GitHub checks are unavailable")
	}
	client := refresh.Client()
	snapshot, err := ghsnapshot.FetchPRSnapshot(ctx, client, installation, owner, name, number)
	if err != nil || snapshot.HeadSHA != head || snapshot.BaseRef == "" ||
		snapshot.Lifecycle == nil || (snapshot.Lifecycle.State != "open" && snapshot.Lifecycle.State != "draft") {
		return snapshot, false, false, err
	}
	repo := fmt.Sprintf("/repos/%s/%s", url.PathEscape(owner), url.PathEscape(name))
	required, err := requiredReviewChecks(ctx, client, installation, repo, snapshot.BaseRef)
	if err != nil {
		return snapshot, false, false, err
	}
	return snapshot, snapshot.Mergeable == "MERGEABLE" && greenCIForReview(snapshot.Contexts, required), failedRequiredReviewCI(snapshot.Contexts, required), nil
}

func requiredReviewChecks(ctx context.Context, client *ghsnapshot.Client, installationID int64, repo, branch string) ([]reviewCheck, error) {
	escaped := url.PathEscape(branch)
	var rules []struct {
		Type       string
		Parameters struct {
			Checks []reviewCheck `json:"required_status_checks"`
		}
	}
	if err := client.GetFreshJSON(ctx, installationID, repo+"/rules/branches/"+escaped, &rules); err != nil {
		return nil, err
	}
	if rules == nil {
		return nil, errors.New("GitHub branch rules response is missing")
	}
	var protection struct {
		Protection *struct {
			Required struct {
				Contexts []string
				Checks   []struct {
					Name  string `json:"context"`
					AppID int64  `json:"app_id"`
				}
			} `json:"required_status_checks"`
		}
	}
	protectionErr := client.GetFreshJSON(ctx, installationID, repo+"/branches/"+escaped, &protection)
	if ctx.Err() != nil || errors.Is(protectionErr, context.DeadlineExceeded) {
		return nil, errors.Join(ctx.Err(), protectionErr)
	}
	var checks []reviewCheck
	for _, rule := range rules {
		if rule.Type == "required_status_checks" {
			checks = append(checks, rule.Parameters.Checks...)
		}
	}
	if protectionErr == nil && protection.Protection != nil {
		for _, check := range protection.Protection.Required.Checks {
			checks = append(checks, reviewCheck(check))
		}
		for _, name := range protection.Protection.Required.Contexts {
			checks = append(checks, reviewCheck{Name: name})
		}
	}
	return checks, nil
}

func greenCIForReview(checks []ghsnapshot.CheckContext, required []reviewCheck) bool {
	hasRequired := false
	for _, check := range required {
		if !isReviewInput(check.Name) {
			continue
		}
		hasRequired = true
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
	if !hasRequired {
		for _, check := range checks {
			if isReviewInput(check.Name) && !passingReviewCheck(check) {
				return false
			}
		}
	}
	return true
}

// A missing or pending check can keep review waiting. Only a terminal
// failure on a matching required context is evidence for an early hand-back.
func failedRequiredReviewCI(checks []ghsnapshot.CheckContext, required []reviewCheck) bool {
	for _, requirement := range required {
		if !isReviewInput(requirement.Name) {
			continue
		}
		for _, check := range checks {
			if check.Name != requirement.Name || (requirement.AppID > 0 && requirement.AppID != check.AppID) || check.Status != "completed" {
				continue
			}
			switch check.Conclusion {
			case "failure", "cancelled", "timed_out", "action_required", "startup_failure", "stale", "error":
				return true
			}
		}
	}
	return false
}

func passingReviewCheck(check ghsnapshot.CheckContext) bool {
	return check.Status == "completed" && (check.Conclusion == "success" ||
		check.Conclusion == "neutral" || check.Conclusion == "skipped")
}

func (h *Handler) storedReviewWasRed(ctx context.Context, pr db.ListPullRequestsByIssueRow) bool {
	if pr.SnapshotHeadSha != pr.HeadSha || !pr.SnapshotFetchedAt.Valid ||
		time.Since(pr.SnapshotFetchedAt.Time) > ghsnapshot.StaleThreshold {
		return false
	}
	checks, err := h.Queries.ListGitHubPRCheckRunsForCompare(ctx, pr.ID)
	if err != nil {
		return false
	}
	for _, check := range checks {
		if check.HeadSha == pr.HeadSha && isReviewInput(check.Name) && check.Status == "completed" &&
			!passingReviewCheck(ghsnapshot.CheckContext{Status: check.Status, Conclusion: check.Conclusion.String}) {
			return true
		}
	}
	return false
}
