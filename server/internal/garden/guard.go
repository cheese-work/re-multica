package garden

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
)

var (
	mergeMarkerRe = regexp.MustCompile(`(?i)\[(squash|merge)\]`)
	issueKeyRe    = regexp.MustCompile(`(?i)\b[a-z][a-z0-9]{0,9}-[1-9][0-9]{0,8}\b`)
)

type CheckRunWriter interface {
	Enabled() bool
	CreateCheckRun(ctx context.Context, installationID int64, owner, repo string, req ghsnapshot.CheckRunRequest) error
}
type PullRequestEvent struct {
	DeliveryID, Action, RepoOwner, RepoName, Title, HeadSHA, AuthorLogin string
	InstallationID                                                       int64
	PRNumber                                                             int32
	UpdatedAt                                                            time.Time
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

type prProgress struct {
	updatedAt      time.Time
	headSHA, title string
}
type Guard struct {
	writer         CheckRunWriter
	enabled        bool
	stripes        [64]sync.Mutex
	mu             sync.Mutex
	seenDeliveries map[string]struct{}
	prStates       map[string]prProgress
}

func New(writer CheckRunWriter) *Guard {
	return &Guard{writer: writer, enabled: writer != nil && writer.Enabled()}
}
func NewFromEnv(writer CheckRunWriter) *Guard {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("MULTICA_GARDEN_GUARD_ENABLED")))
	return &Guard{writer: writer, enabled: writer != nil && writer.Enabled() && v != "false" && v != "0"}
}
func (g *Guard) Enabled() bool { return g != nil && g.enabled && g.writer != nil && g.writer.Enabled() }

// EvaluateTitle validates [squash]/[merge] and a generic PREFIX-NUMBER issue key.
func EvaluateTitle(rawTitle string) Evaluation {
	title := strings.TrimSpace(rawTitle)
	var violations []string
	var hasSquash, hasMerge bool
	for _, m := range mergeMarkerRe.FindAllStringSubmatch(title, -1) {
		hasSquash = hasSquash || strings.EqualFold(m[1], "squash")
		hasMerge = hasMerge || strings.EqualFold(m[1], "merge")
	}
	switch {
	case !hasSquash && !hasMerge:
		violations = append(violations, "- missing_merge_marker: Add [squash] or [merge] to the PR title.")
	case hasSquash && hasMerge:
		violations = append(violations, "- conflicting_merge_marker: PR title contains both [squash] and [merge]; keep only one.")
	}
	if !issueKeyRe.MatchString(title) {
		violations = append(violations, "- missing_issue_key: Include an issue key (e.g. KEY-123) in the PR title.")
	}
	if len(violations) == 0 && title != "" {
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
	prRef := fmt.Sprintf("%s/%s#%d", strings.ToLower(owner), strings.ToLower(repo), ev.PRNumber)
	key := fmt.Sprintf("%d:%s", ev.InstallationID, prRef)
	stripe := &g.stripes[uint64(ev.InstallationID*31+int64(ev.PRNumber))%64]
	stripe.Lock()
	defer stripe.Unlock()
	g.mu.Lock()
	_, dupDelivery := g.seenDeliveries[ev.DeliveryID]
	prev, hasPrev := g.prStates[key]
	g.mu.Unlock()
	switch {
	case ev.DeliveryID != "" && dupDelivery:
		return OutcomeSkippedDuplicate, nil
	case hasPrev && !prev.updatedAt.IsZero() && (ev.UpdatedAt.IsZero() || ev.UpdatedAt.Before(prev.updatedAt)):
		return OutcomeSkippedStale, nil
	case hasPrev && prev.headSHA == sha && prev.title == title && (ev.UpdatedAt.IsZero() || !ev.UpdatedAt.After(prev.updatedAt)):
		return OutcomeSkippedDuplicate, nil
	}
	eval := EvaluateTitle(title)
	if err := g.writer.CreateCheckRun(ctx, ev.InstallationID, owner, repo, ghsnapshot.CheckRunRequest{
		Name: CheckName, HeadSHA: sha, Status: "completed", Conclusion: eval.Conclusion,
		ExternalID: "multica-garden-guard:" + prRef, Output: &ghsnapshot.CheckRunOutput{Title: eval.Title, Summary: eval.Summary},
	}); errors.Is(err, ghsnapshot.ErrCheckRunWriteDenied) {
		return OutcomeDenied, err
	} else if err != nil {
		return OutcomeError, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if ev.DeliveryID != "" {
		if g.seenDeliveries == nil || len(g.seenDeliveries) >= 2048 {
			g.seenDeliveries = map[string]struct{}{}
		}
		g.seenDeliveries[ev.DeliveryID] = struct{}{}
	}
	if g.prStates == nil || len(g.prStates) >= 4096 {
		g.prStates = map[string]prProgress{}
	}
	g.prStates[key] = prProgress{ev.UpdatedAt, sha, title}
	return OutcomeWritten, nil
}
