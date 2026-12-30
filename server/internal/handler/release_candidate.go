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
	releaseCandidateNumber     = regexp.MustCompile(`^(0[1-9]|[1-9][0-9]+)$`)
	releaseCandidateRepo       = regexp.MustCompile(`(?i)^[a-z]{2,3}[0-9]{3}`)
	releaseCandidateNonProduct = regexp.MustCompile(`(?i)^(\.github|docs?|evidence|scripts|tests?|tools)/|(^|/)src/(test[^/]*|androidTest[^/]*)/|^[^/]+\.(md|mdx|rst|adoc)$`)
)

// checkReleaseCandidates guards linked app merges before any completion write.
// Other open pull requests are included in the report and cannot hold an RC.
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
	var approved []string
	var reports []string
	var refusedRepo string
	for _, pr := range prs {
		if pr.State != "merged" || !strings.EqualFold(pr.RepoOwner, org) || !releaseCandidateRepo.MatchString(pr.RepoName) {
			continue
		}
		repo := org + "/" + pr.RepoName
		if approved == nil {
			approved, err = h.releaseCandidateRepos(ctx, issue.WorkspaceID, org)
			if err != nil {
				report := "RC status unavailable. Retry once the app scope policy is readable."
				return report, releaseCandidateRejection(target, repo, report)
			}
		}
		if !slices.ContainsFunc(approved, func(name string) bool { return strings.EqualFold(name, pr.RepoName) }) {
			continue
		}
		report, included, err := releaseCandidateReport(ctx, h.PRRefresh.Client(), pr.InstallationID, repo, pr.PrNumber, pr.ChecksRollupState.String)
		if err != nil {
			slog.Warn("release candidate status unavailable", "repo", repo, "pr", pr.PrNumber, "err", err)
			report = fmt.Sprintf("%s#%d · RC status unavailable. Retry to read the milestone from GitHub.", repo, pr.PrNumber)
		}
		if report != "" {
			reports = append(reports, report)
		}
		if !included && refusedRepo == "" {
			refusedRepo = repo
		}
	}
	report := strings.Join(reports, "\n\n")
	if refusedRepo != "" {
		return report, releaseCandidateRejection(target, refusedRepo, report)
	}
	return report, nil
}

func releaseCandidateRejection(target, repo, report string) *transitiongate.Rejection {
	return &transitiongate.Rejection{Code: "release_candidate_required", Status: target, PullRequest: repo,
		Reason: report, Hint: "Retry the status change after a release candidate tag contains the merge commit."}
}

func (h *Handler) releaseCandidateRepos(ctx context.Context, workspaceID pgtype.UUID, org string) ([]string, error) {
	ws, err := h.Queries.GetWorkspace(ctx, workspaceID)
	if err != nil || !githubFeaturesEnabled(ws) {
		return nil, errors.New("workspace GitHub policy unavailable")
	}
	raw, status, reason := h.workspaceAppScopePolicy(ctx, ws)
	if status != 0 {
		return nil, errors.New(reason)
	}
	var policy struct {
		Version int                 `json:"version"`
		Repos   map[string][]string `json:"repository_allowlist"`
	}
	if err := json.Unmarshal(raw, &policy); err != nil || policy.Version != 1 || len(policy.Repos[org]) == 0 {
		return nil, errors.New("invalid app scope policy")
	}
	return policy.Repos[org], nil
}

func releaseCandidateReport(ctx context.Context, gh *ghsnapshot.Client, installation int64, repo string, number int32, checks string) (string, bool, error) {
	if !gh.Enabled() || installation == 0 {
		return "", false, errors.New("GitHub App read access is unavailable")
	}
	base := "/repos/" + repo
	get := func(endpoint string, out any) error { return gh.GetFreshJSON(ctx, installation, base+endpoint, out) }
	prPath := fmt.Sprintf("/pulls/%d", number)
	var merged struct {
		Merged    bool      `json:"merged"`
		MergedAt  time.Time `json:"merged_at"`
		SHA       string    `json:"merge_commit_sha"`
		FileCount int       `json:"changed_files"`
		Base      struct{ Ref string }
	}
	if err := get(prPath, &merged); err != nil {
		return "", false, err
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
		if err := get(fmt.Sprintf("%s/files?per_page=100&page=%d", prPath, seen/100+1), &files); err != nil {
			return "", false, err
		}
		if len(files) != min(100, merged.FileCount-seen) {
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
	tagPrefix := "refs/tags/" + version + "-rc"
	var refs []struct{ Ref string }
	if err := get("/git/matching-refs/tags/"+version+"-rc", &refs); err != nil {
		return "", false, err
	}
	var tags []string
	for _, ref := range refs {
		if suffix, matched := strings.CutPrefix(ref.Ref, tagPrefix); matched && releaseCandidateNumber.MatchString(suffix) {
			tags = append(tags, ref.Ref)
		}
	}
	slices.SortFunc(tags, func(a, b string) int {
		return cmp.Or(len(b)-len(a), strings.Compare(b, a))
	})
	covered := ""
	for _, tag := range tags {
		var cmp struct{ Status string }
		if err := get("/compare/"+mergeSHA+"..."+url.PathEscape(tag), &cmp); err != nil {
			return "", false, err
		}
		switch cmp.Status {
		case "ahead", "identical":
			covered = strings.TrimPrefix(tag, "refs/tags/")
		case "behind", "diverged":
			continue
		default:
			return "", false, errors.New("unknown comparison status")
		}
		break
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
			if err := get(fmt.Sprintf("%s?per_page=100&page=%d", endpoint, page), &cmp); err != nil {
				return "", false, err
			}
			for _, commit := range cmp.Commits {
				after[commit.SHA] = true
			}
			if len(after) >= cmp.Ahead {
				break
			}
			if len(cmp.Commits) != 100 {
				return "", false, errors.New("incomplete release branch comparison")
			}
		}
	}
	var merged, open []string
	for page := 1; ; page++ {
		var prs []struct {
			Number    int
			State     string
			MergedAt  *time.Time `json:"merged_at"`
			SHA       string     `json:"merge_commit_sha"`
			User      struct{ Login string }
			Assignees []struct{ Login string }
		}
		endpoint := fmt.Sprintf("/pulls?state=all&base=%s&per_page=100&page=%d", url.QueryEscape(branch), page)
		if err := get(endpoint, &prs); err != nil {
			return "", false, err
		}
		for _, pr := range prs {
			ref := fmt.Sprintf("[#%d](https://github.com/%s/pull/%d)", pr.Number, repo, pr.Number)
			switch {
			case pr.MergedAt != nil && (len(tags) == 0 || after[pr.SHA]):
				merged = append(merged, ref)
			case pr.State == "open":
				var holders []string
				for _, user := range pr.Assignees {
					holders = append(holders, escapeMarkdownInline(user.Login))
				}
				if len(holders) == 0 {
					holders = append(holders, "unassigned (author "+escapeMarkdownInline(pr.User.Login)+")")
				}
				open = append(open, ref+" · "+strings.Join(holders, ", "))
			}
		}
		if len(prs) < 100 {
			break
		}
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
