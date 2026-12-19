package garden

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
)

var issueKeyRe = regexp.MustCompile(`(?i)\b[a-z][a-z0-9]{0,9}-[1-9][0-9]{0,8}\b`)

type CheckRunClient interface {
	Enabled() bool
	GetPullRequestHead(ctx context.Context, installationID int64, owner, repo string, number int32) (ghsnapshot.PullRequestHead, error)
	UpsertCheckRun(ctx context.Context, installationID int64, owner, repo string, req ghsnapshot.CheckRunRequest) (bool, error)
}
type PullRequestEvent struct {
	Action, RepoOwner, RepoName, Title, HeadSHA, AuthorLogin string
	InstallationID                                           int64
	PRNumber                                                 int32
}
type Evaluation struct {
	Passed                     bool
	Conclusion, Title, Summary string
	Violations                 []string
}
type Outcome string

const (
	CheckName               = "multica/garden-guard"
	OutcomeWritten          = Outcome("written")
	OutcomeSkippedDisabled  = Outcome("skipped_disabled")
	OutcomeSkippedAction    = Outcome("skipped_action")
	OutcomeSkippedDuplicate = Outcome("skipped_duplicate")
	OutcomeSkippedStale     = Outcome("skipped_stale")
	OutcomeDenied           = Outcome("denied")
	OutcomeError            = Outcome("error")
)

type Guard struct {
	client  CheckRunClient
	enabled bool
	stripes [64]sync.Mutex
}

func New(c CheckRunClient) *Guard { return &Guard{client: c, enabled: c != nil && c.Enabled()} }
func NewFromEnv(c CheckRunClient) *Guard {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("MULTICA_GARDEN_GUARD_ENABLED")))
	return &Guard{client: c, enabled: c != nil && c.Enabled() && (v == "true" || v == "1")}
}
func (g *Guard) Enabled() bool { return g != nil && g.enabled && g.client != nil && g.client.Enabled() }
func EvaluateTitle(rawTitle string) Evaluation {
	title := strings.TrimSpace(rawTitle)
	hasSquash, hasMerge := strings.Contains(strings.ToLower(title), "[squash]"), strings.Contains(strings.ToLower(title), "[merge]")
	var violations []string
	if !hasSquash && !hasMerge {
		violations = append(violations, "- missing_merge_marker: Add [squash] or [merge] to the PR title.")
	} else if hasSquash && hasMerge {
		violations = append(violations, "- conflicting_merge_marker: PR title contains both [squash] and [merge]; keep only one.")
	}
	if !issueKeyRe.MatchString(title) {
		violations = append(violations, "- missing_issue_key: Include an issue key (e.g. KEY-123) in the PR title.")
	}
	if len(violations) == 0 {
		return Evaluation{true, "success", "PR title check passed", "PR title contains a valid merge marker and issue key.", nil}
	}
	return Evaluation{false, "failure", "PR title check failed", strings.Join(violations, "\n"), violations}
}
func (g *Guard) HandlePullRequest(ctx context.Context, ev PullRequestEvent) (Outcome, error) {
	owner, repo, sha, title := strings.TrimSpace(ev.RepoOwner), strings.TrimSpace(ev.RepoName), strings.TrimSpace(ev.HeadSHA), strings.TrimSpace(ev.Title)
	switch {
	case !g.Enabled():
		return OutcomeSkippedDisabled, nil
	case ev.Action != "opened" && ev.Action != "edited" && ev.Action != "synchronize" && ev.Action != "reopened":
		return OutcomeSkippedAction, nil
	case ev.InstallationID <= 0 || ev.PRNumber <= 0 || owner == "" || repo == "" || sha == "":
		return OutcomeError, errors.New("garden guard: incomplete pull request scope")
	}
	stripe := &g.stripes[uint64(ev.InstallationID*31+int64(ev.PRNumber))%64]
	stripe.Lock()
	defer stripe.Unlock()
	live, err := g.client.GetPullRequestHead(ctx, ev.InstallationID, owner, repo, ev.PRNumber)
	liveSHA, liveTitle, liveState := strings.TrimSpace(live.HeadSHA), strings.TrimSpace(live.Title), strings.TrimSpace(live.State)
	switch {
	case err != nil:
		return OutcomeError, err
	case liveSHA == "" || liveState == "":
		return OutcomeError, errors.New("garden guard: incomplete pull request state")
	case liveSHA != sha || liveTitle != title || !strings.EqualFold(liveState, "open"):
		return OutcomeSkippedStale, nil
	}
	eval := EvaluateTitle(title)
	written, err := g.client.UpsertCheckRun(ctx, ev.InstallationID, owner, repo, ghsnapshot.CheckRunRequest{Name: CheckName, HeadSHA: sha, Status: "completed", Conclusion: eval.Conclusion, ExternalID: fmt.Sprintf("multica-garden-guard:%s/%s#%d", strings.ToLower(owner), strings.ToLower(repo), ev.PRNumber), Output: &ghsnapshot.CheckRunOutput{Title: eval.Title, Summary: eval.Summary}})
	switch {
	case errors.Is(err, ghsnapshot.ErrCheckRunWriteDenied):
		return OutcomeDenied, err
	case err != nil:
		return OutcomeError, err
	case !written:
		return OutcomeSkippedDuplicate, nil
	}
	return OutcomeWritten, nil
}
