package handler

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/transitiongate"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var (
	releaseCandidateBranch     = regexp.MustCompile(`^release/([0-9]+\.[0-9]+\.[0-9]+)$`)
	releaseCandidateName       = regexp.MustCompile(`^(CI |refs/tags/)[0-9]+\.[0-9]+\.[0-9]+-rc(0[1-9]|[1-9][0-9]+)$`)
	releaseCandidateRepo       = regexp.MustCompile(`(?i)^[a-z]{2,3}[0-9]{3}`)
	releaseCandidateNonProduct = regexp.MustCompile(`(?i)^(\.github|docs?|evidence|scripts|tests?|tools)/|(^|/)src/(test[^/]*|androidTest[^/]*)/|^[^/]+\.(md|mdx|rst|adoc)$`)
)

// Open PRs are reported but never hold an RC.
func (h *Handler) checkReleaseCandidates(ctx context.Context, issue db.Issue, target string) (string, error) {
	org := strings.ToLower(strings.TrimSpace(os.Getenv(ciguard.AppScopeOrgEnv)))
	if org == "" {
		return "", nil
	}
	prs, err := h.Queries.ListPullRequestsByIssue(ctx, issue.ID)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var approved, reports []string
	var rejection error
	for _, pr := range prs {
		if pr.State != "merged" || !strings.EqualFold(pr.RepoOwner, org) || !releaseCandidateRepo.MatchString(pr.RepoName) {
			continue
		}
		repo := org + "/" + pr.RepoName
		if approved == nil {
			approved = h.releaseCandidateRepos(ctx, issue.WorkspaceID, org)
			if len(approved) == 0 {
				report := "RC blocked by unreadable app scope policy. Holder · workspace admin. ETA unknown until access returns."
				return report, releaseCandidateRejection(target, repo, report)
			}
		}
		if !slices.ContainsFunc(approved, func(name string) bool { return strings.EqualFold(name, pr.RepoName) }) {
			continue
		}
		report, included, err := releaseCandidateReport(ctx, h.PRRefresh.Client(), pr.InstallationID, repo, pr.PrNumber, pr.ChecksRollupState.String)
		if err != nil {
			slog.Warn("release candidate status unavailable", "repo", repo, "pr", pr.PrNumber, "err", err)
			report = fmt.Sprintf("%s#%d · RC blocked by unavailable GitHub evidence. Holder · release owner. ETA unknown until retry.", repo, pr.PrNumber)
		}
		if report != "" {
			reports = append(reports, report)
		}
		if !included && rejection == nil {
			rejection = releaseCandidateRejection(target, repo, report)
		}
	}
	return strings.Join(reports, "\n\n"), rejection
}

func releaseCandidateRejection(target, repo, report string) *transitiongate.Rejection {
	return &transitiongate.Rejection{Code: "release_candidate_required", Status: target, PullRequest: repo,
		Reason: report, Hint: "Retry the status change after a release candidate tag contains the merge commit."}
}

func (h *Handler) releaseCandidateRepos(ctx context.Context, workspaceID pgtype.UUID, org string) []string {
	ws, err := h.Queries.GetWorkspace(ctx, workspaceID)
	if err != nil || !githubFeaturesEnabled(ws) {
		return nil
	}
	raw, _, _ := h.workspaceAppScopePolicy(ctx, ws)
	var policy struct {
		Version int                 `json:"version"`
		Repos   map[string][]string `json:"repository_allowlist"`
	}
	if json.Unmarshal(raw, &policy) != nil || policy.Version != 1 {
		return nil
	}
	return policy.Repos[org]
}

type milestonePR struct {
	Number    int
	State     string
	Merged    bool
	MergedAt  time.Time `json:"merged_at"`
	SHA       string    `json:"merge_commit_sha"`
	FileCount int       `json:"changed_files"`
	Base      struct{ Ref string }
	User      struct{ Login string }
	Assignees []struct{ Login string }
}

func releaseCandidateReport(ctx context.Context, gh *ghsnapshot.Client, installation int64, repo string, number int32, checks string) (string, bool, error) {
	base := "/repos/" + repo
	get := func(endpoint string, out any) error { return gh.GetFreshJSON(ctx, installation, base+endpoint, out) }
	prPath := fmt.Sprintf("/pulls/%d", number)
	var merged milestonePR
	if !gh.Enabled() || installation == 0 || get(prPath, &merged) != nil {
		return "", false, errors.New("GitHub pull request unavailable")
	}
	version := releaseCandidateBranch.FindStringSubmatch(merged.Base.Ref)
	if version == nil {
		return "", true, nil
	}
	if !merged.Merged || merged.MergedAt.IsZero() || !deploySHARe.MatchString(merged.SHA) || merged.FileCount < 1 {
		return "", false, errors.New("incomplete merge evidence")
	}
	for seen := 0; seen < merged.FileCount; {
		var files []struct {
			Name     string `json:"filename"`
			Previous string `json:"previous_filename"`
		}
		if get(fmt.Sprintf("%s/files?per_page=100&page=%d", prPath, seen/100+1), &files) != nil || len(files) != min(100, merged.FileCount-seen) {
			return "", false, errors.New("incomplete pull request file list")
		}
		for _, f := range files {
			if !releaseCandidateNonProduct.MatchString(f.Name) || (f.Previous != "" && !releaseCandidateNonProduct.MatchString(f.Previous)) {
				return readReleaseCandidateMilestone(get, repo, version[1], merged.SHA, merged.MergedAt, checks)
			}
		}
		seen += len(files)
	}
	return "", true, nil
}

func readReleaseCandidateMilestone(get func(string, any) error, repo, version, mergeSHA string, mergedAt time.Time, checks string) (string, bool, error) {
	var refs []struct{ Ref string }
	if err := get("/git/matching-refs/tags/"+version+"-rc", &refs); err != nil {
		return "", false, err
	}
	var tags []string
	for _, ref := range refs {
		if strings.HasPrefix(ref.Ref, "refs/tags/"+version+"-rc") && releaseCandidateName.MatchString(ref.Ref) {
			tags = append(tags, ref.Ref)
		}
	}
	slices.SortFunc(tags, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(b, a)) })
	covered := ""
	for _, tag := range tags {
		var cmp struct{ Status string }
		if err := get("/compare/"+mergeSHA+"..."+url.PathEscape(tag), &cmp); err != nil {
			return "", false, err
		}
		if cmp.Status == "ahead" || cmp.Status == "identical" {
			covered = strings.TrimPrefix(tag, "refs/tags/")
			break
		}
		if cmp.Status != "behind" && cmp.Status != "diverged" {
			return "", false, errors.New("unknown comparison status")
		}
	}
	state := "RC owed"
	switch {
	case covered != "":
		state = "RC ok (" + covered + " contains the merge)"
	case strings.EqualFold(checks, "failure"), strings.EqualFold(checks, "error"):
		state = "RC red (merged PR checks failed)"
	case time.Since(mergedAt) < time.Hour:
		state = "RC fresh (merge is less than one hour old)"
	}
	if covered == "" {
		state += " · Blocked because no RC tag contains the merge · RC holder · release owner (build approval) · ETA " + releaseCandidateETA(get)
	}
	branch := "release/" + version
	after := map[string]bool{}
	last := "none"
	if len(tags) > 0 {
		last = strings.TrimPrefix(tags[0], "refs/tags/")
		for page := 1; ; page++ {
			var cmp struct {
				Ahead   int `json:"ahead_by"`
				Commits []struct{ SHA string }
			}
			endpoint := "/compare/" + url.PathEscape(tags[0]) + "..." + url.PathEscape(branch)
			if get(fmt.Sprintf("%s?per_page=100&page=%d", endpoint, page), &cmp) != nil || len(cmp.Commits) != min(100, cmp.Ahead-len(after)) {
				return "", false, errors.New("incomplete release branch comparison")
			}
			for _, commit := range cmp.Commits {
				after[commit.SHA] = true
			}
			if len(after) >= cmp.Ahead {
				break
			}

		}
	}
	var merged, open []string
	for page, more := 1, true; more; page++ {
		var prs []milestonePR
		endpoint := fmt.Sprintf("/pulls?state=all&base=%s&per_page=100&page=%d", url.QueryEscape(branch), page)
		if err := get(endpoint, &prs); err != nil {
			return "", false, err
		}
		for _, pr := range prs {
			ref := fmt.Sprintf("[#%d](https://github.com/%s/pull/%d)", pr.Number, repo, pr.Number)
			switch {
			case !pr.MergedAt.IsZero() && (len(tags) == 0 || after[pr.SHA]):
				merged = append(merged, ref)
			case pr.State == "open":
				var holders []string
				for _, user := range pr.Assignees {
					holders = append(holders, escapeMarkdownInline(user.Login))
				}
				holder := cmp.Or(strings.Join(holders, ", "), "unassigned (author "+escapeMarkdownInline(pr.User.Login)+")")
				open = append(open, ref+" · "+holder)
			}
		}
		more = len(prs) == 100
	}
	report := fmt.Sprintf("%s `%s` · **%s**\n\nLatest RC · %s\n\nMerged since RC · %s\n\nOpen PRs · %s",
		repo, branch, state, last, cmp.Or(strings.Join(merged, ", "), "none"), cmp.Or(strings.Join(open, " · "), "none"))
	return report, covered != "", nil
}

func (h *Handler) noteReleaseCandidate(ctx context.Context, issue db.Issue, report string) error {
	id := pgtype.UUID{Bytes: uuid.NewSHA1(issue.ID.Bytes, []byte("release candidate\n"+report)), Valid: true}
	return h.noteIssueNotice(ctx, issue, report, pgtype.UUID{}, id)
}

type releaseCandidatesContextKey struct{}

func releaseCandidateETA(get func(string, any) error) string {
	var history struct {
		Runs []struct {
			Name  string
			Start time.Time `json:"run_started_at"`
			End   time.Time `json:"updated_at"`
		} `json:"workflow_runs"`
	}
	if get("/actions/workflows/ci.yml/runs?status=success&per_page=100", &history) == nil {
		for _, run := range history.Runs {
			if strings.HasPrefix(run.Name, "CI ") && releaseCandidateName.MatchString(run.Name) && !run.Start.IsZero() && run.End.After(run.Start) {
				return run.End.Sub(run.Start).Round(time.Second).String() + " from build start (last successful RC build)"
			}
		}
	}
	return "unknown (no readable successful RC build history)"
}
