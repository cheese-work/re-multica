package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var agentReviewSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

var agentReviewNoWrite sync.Once

// RecordAgentReviewPass (POST /api/issues/{id}/pull-requests/{prId}/agent-review-pass) stores an
// active run's PASS for a PR linked to its issue; the reviewer lab comes from the run's runtime.
func (h *Handler) RecordAgentReviewPass(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if !featureflags.AgentReviewStatusEnabled(r.Context(), h.FeatureFlags) {
		writeError(w, http.StatusForbidden, "agent review is disabled")
		return
	}
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeError(w, http.StatusForbidden, "only an agent run can record a review PASS")
		return
	}
	ctx := r.Context()
	taskID, _ := util.ParseUUID(r.Header.Get("X-Task-ID")) // an invalid ID matches no task
	task, err := h.Queries.GetAgentTask(ctx, taskID)
	if err != nil || uuidToString(task.AgentID) != r.Header.Get("X-Agent-ID") || task.IssueID != issue.ID ||
		(task.Status != "running" && task.Status != "dispatched") {
		writeError(w, http.StatusForbidden, "only an active run on this issue can record a review PASS")
		return
	}
	prID, _ := util.ParseUUID(chi.URLParam(r, "prId"))
	pr, err := h.Queries.GetGitHubPullRequestInWorkspace(ctx, db.GetGitHubPullRequestInWorkspaceParams{ID: prID, WorkspaceID: issue.WorkspaceID})
	linked, lerr := h.Queries.ListIssueIDsForPullRequest(ctx, pr.ID)
	if err != nil || lerr != nil || !slices.Contains(linked, issue.ID) {
		writeError(w, http.StatusNotFound, "pull request not linked to this issue")
		return
	}
	var req struct {
		HeadSHA string   `json:"head_sha"`
		BaseSHA string   `json:"base_sha"`
		Labels  []string `json:"labels"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() || req.Labels == nil ||
		!agentReviewSHA.MatchString(req.HeadSHA) || !agentReviewSHA.MatchString(req.BaseSHA) {
		writeError(w, http.StatusBadRequest, "body must be exactly {head_sha, base_sha, labels}: full lowercase SHAs and a label array")
		return
	}
	runtime, err := h.Queries.GetAgentRuntimeForWorkspace(ctx, db.GetAgentRuntimeForWorkspaceParams{ID: task.RuntimeID, WorkspaceID: issue.WorkspaceID})
	lab := agentreview.LabForProvider(runtime.Provider)
	if err != nil || lab == "" {
		writeError(w, http.StatusForbidden, "this run's runtime has no known model lab")
		return
	}
	pass, err := h.Queries.UpsertAgentReviewPass(ctx, db.UpsertAgentReviewPassParams{WorkspaceID: issue.WorkspaceID, PullRequestID: pr.ID,
		IssueID: issue.ID, TaskID: task.ID, ReviewerAgentID: task.AgentID, ReviewerLab: lab, HeadSha: req.HeadSHA, BaseSha: req.BaseSHA, Labels: req.Labels})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to record review PASS")
		return
	}
	d, posted := h.evaluateAgentReview(ctx, pr, pr.HeadSha)
	writeJSON(w, http.StatusOK, map[string]any{"reviewer_lab": pass.ReviewerLab, "state": d.State, "description": d.Description, "posted": posted})
}

// evaluateAgentReview posts the agent-review status on the head of a PR with a PASS, one PR at a time, only with
// the flag on. An unlinked PASS turns pending and is dropped; an unreadable PR turns fallbackHead pending and retries.
func (h *Handler) evaluateAgentReview(ctx context.Context, pr db.GithubPullRequest, fallbackHead string) (agentreview.Decision, bool) {
	d := agentreview.Decision{State: agentreview.StatePending, Description: "Pull request state unreadable; no decision"}
	client := h.PRRefresh.Client()
	if !featureflags.AgentReviewStatusEnabled(ctx, h.FeatureFlags) {
		return d, false
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return d, false
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('agent-review:' || $1::text, 0))", pr.ID)
	q := h.Queries.WithTx(tx)
	pass, perr := q.GetAgentReviewPass(ctx, db.GetAgentReviewPassParams{WorkspaceID: pr.WorkspaceID, PullRequestID: pr.ID})
	linked, lerr := q.ListIssueIDsForPullRequest(ctx, pr.ID)
	bound, berr := q.ListGitHubInstallationsByInstallationID(ctx, pr.InstallationID)
	if errors.Join(err, perr, lerr, berr) != nil || !client.Enabled() {
		return d, false
	}
	head, unlinked, readFailed := fallbackHead, !slices.Contains(linked, pass.IssueID), false
	switch {
	case unlinked:
		d.Description = "PASS issue unlinked from this pull request; review again"
	case len(bound) != 1:
		d.Description = "GitHub App bound to several workspaces; no decision"
	default:
		state, err := h.readAgentReviewPR(ctx, client, pr)
		if readFailed = err != nil; readFailed {
			slog.Warn("agent-review: read pull request failed", "pr_id", uuidToString(pr.ID), "err", err)
			break
		}
		labels := append([]string{}, pass.Labels...) // NOT NULL column: nil can only mean empty
		d, head = agentreview.Decide(state, &agentreview.Pass{HeadSHA: pass.HeadSha, BaseSHA: pass.BaseSha, Labels: labels, ReviewerLab: pass.ReviewerLab}), state.HeadSHA
	}
	if !agentReviewSHA.MatchString(head) {
		return d, false
	}
	desc := fmt.Sprintf("v%s %.132s", agentreview.Version, d.Description) // GitHub allows 140 characters
	path := fmt.Sprintf("/repos/%s/%s/statuses/%s", url.PathEscape(pr.RepoOwner), url.PathEscape(pr.RepoName), head)
	switch err = client.PostCommitStatus(ctx, pr.InstallationID, path, d.State, agentreview.Context, desc); {
	case errors.Is(err, ghsnapshot.ErrStatusesNotWritable):
		agentReviewNoWrite.Do(func() { slog.Warn("agent-review: GitHub App lacks statuses:write; posting no status") })
	case err != nil:
		slog.Warn("agent-review: post status failed", "pr_id", uuidToString(pr.ID), "err", err)
	}
	retry := (err != nil && !errors.Is(err, ghsnapshot.ErrStatusesNotWritable)) || readFailed
	if unlinked && err == nil {
		err = q.DeleteAgentReviewPass(ctx, db.DeleteAgentReviewPassParams{WorkspaceID: pr.WorkspaceID, PullRequestID: pr.ID})
	} else if serr := q.SetAgentReviewPassRetry(ctx, db.SetAgentReviewPassRetryParams{WorkspaceID: pr.WorkspaceID, PullRequestID: pr.ID,
		RetryAt: pgtype.Timestamptz{Time: time.Now().Add(time.Minute), Valid: retry}}); serr != nil {
		err = serr
	}
	if cerr := tx.Commit(ctx); cerr != nil && err == nil {
		slog.Warn("agent-review: save evaluation failed", "pr_id", uuidToString(pr.ID), "err", cerr)
	}
	return d, err == nil
}

// RunAgentReviewRetries re-evaluates, every minute, PRs whose last read or status post failed.
func (h *Handler) RunAgentReviewRetries(ctx context.Context) {
	for ticker := time.NewTicker(time.Minute); ctx.Err() == nil; {
		select {
		case <-ctx.Done():
		case now := <-ticker.C:
			h.retryAgentReviews(ctx, now)
		}
	}
}

func (h *Handler) retryAgentReviews(ctx context.Context, now time.Time) {
	rows, err := h.Queries.ListDueAgentReviewPullRequests(ctx, pgtype.Timestamptz{Time: now, Valid: true})
	if err != nil {
		slog.Warn("agent-review: list retries failed", "err", err)
	}
	for _, row := range rows {
		h.evaluateAgentReview(ctx, row.GithubPullRequest, row.GithubPullRequest.HeadSha)
	}
}

// readAgentReviewPR reads head, base, labels (null stays unknown), every changed path and author labs;
// state that moves while reading, or a list GitHub truncates, is an error.
func (h *Handler) readAgentReviewPR(ctx context.Context, client *ghsnapshot.Client, pr db.GithubPullRequest) (agentreview.PR, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(pr.RepoOwner), url.PathEscape(pr.RepoName), pr.PrNumber)
	var meta, again struct {
		Head, Base struct{ SHA string }
		Labels     []struct{ Name string }
		Commits    int `json:"commits"`
		Changed    int `json:"changed_files"`
	}
	var files []struct {
		Filename string `json:"filename"`
		Previous string `json:"previous_filename"`
	}
	var commits []struct {
		Commit struct{ Author struct{ Name string } }
	}
	var out agentreview.PR
	err := client.GetJSON(ctx, pr.InstallationID, path, &meta)
	if err == nil {
		err = agentReviewPages(ctx, client, pr, path+"/files", meta.Changed, &files)
	}
	if err == nil {
		err = agentReviewPages(ctx, client, pr, path+"/commits", meta.Commits, &commits)
	}
	if err == nil {
		err = client.GetJSON(ctx, pr.InstallationID, path, &again)
	}
	if err == nil && (again.Head != meta.Head || again.Base != meta.Base || !slices.Equal(again.Labels, meta.Labels)) {
		err = errors.New("pull request changed while it was read")
	}
	if err != nil {
		return out, err
	}
	out.HeadSHA, out.BaseSHA = meta.Head.SHA, meta.Base.SHA
	if meta.Labels != nil {
		out.Labels = []string{}
	}
	for _, l := range meta.Labels {
		out.Labels = append(out.Labels, l.Name)
	}
	for _, f := range files {
		out.Files = append(out.Files, f.Filename, f.Previous)
	}
	authors := make([]string, len(commits))
	for i, c := range commits {
		authors[i] = c.Commit.Author.Name
	}
	// "<Agent> (Multica)" authors get the labs of every runtime that agent ran on for a linked
	// issue; an author without such a run, or any other author, is unknown ("").
	rows, err := h.Queries.ListPullRequestAuthorProviders(ctx, db.ListPullRequestAuthorProvidersParams{PullRequestID: pr.ID, WorkspaceID: pr.WorkspaceID, Authors: authors})
	ran := map[string][]string{}
	for _, row := range rows {
		ran[row.Author] = append(ran[row.Author], agentreview.LabForProvider(row.Provider))
	}
	for _, a := range authors {
		if len(ran[a]) == 0 {
			ran[a] = []string{""}
		}
		out.AuthorLabs = append(out.AuthorLabs, ran[a]...)
	}
	return out, err
}

// agentReviewPages appends want items, 100 per page; a short list is an error.
func agentReviewPages[T any](ctx context.Context, client *ghsnapshot.Client, pr db.GithubPullRequest, path string, want int, all *[]T) error {
	for page := 1; len(*all) < want; page++ {
		var batch []T
		if err := client.GetJSON(ctx, pr.InstallationID, fmt.Sprintf("%s?per_page=100&page=%d", path, page), &batch); err != nil {
			return err
		}
		if len(batch) == 0 {
			return fmt.Errorf("github listed %d of %d items at %s", len(*all), want, path)
		}
		*all = append(*all, batch...)
	}
	return nil
}
