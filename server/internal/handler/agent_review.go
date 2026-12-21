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
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var agentReviewSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// agentReviewNoWrite remembers installations already logged as lacking statuses:write.
var agentReviewNoWrite sync.Map

// AgentReviewPassResponse is the stored reviewer lab and the status it produced.
type AgentReviewPassResponse struct {
	ReviewerLab string `json:"reviewer_lab"`
	State       string `json:"state"`
	Description string `json:"description"`
	Posted      bool   `json:"posted"`
}

// RecordAgentReviewPass (POST /api/issues/{id}/pull-requests/{prId}/agent-review-pass)
// stores an active run's PASS for the head, base and labels it reviewed on a
// PR linked to the run's issue, then posts the agent-review status. The
// reviewer lab comes from the run's runtime provider, never from the request.
func (h *Handler) RecordAgentReviewPass(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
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
	writeJSON(w, http.StatusOK, AgentReviewPassResponse{ReviewerLab: pass.ReviewerLab, State: d.State, Description: d.Description, Posted: posted})
}

// agentReviewRecheck reports whether a pull_request event can change the decision.
func agentReviewRecheck(p *ghPullRequestPayload) bool {
	return slices.Contains([]string{"synchronize", "labeled", "unlabeled", "reopened"}, p.Action) ||
		(p.Action == "edited" && baseRefChanged(p.Changes))
}

// evaluateAgentReview posts the agent-review status on the PR's current head;
// only a PR with a recorded PASS gets one. When the PR cannot be read,
// fallbackHead turns pending so an earlier success cannot outlive a change.
func (h *Handler) evaluateAgentReview(ctx context.Context, pr db.GithubPullRequest, fallbackHead string) (agentreview.Decision, bool) {
	d := agentreview.Decision{State: agentreview.StatePending, Description: "Pull request state unreadable; no decision"}
	pass, err := h.Queries.GetAgentReviewPass(ctx, db.GetAgentReviewPassParams{WorkspaceID: pr.WorkspaceID, PullRequestID: pr.ID})
	client := h.PRRefresh.Client()
	if err != nil || !client.Enabled() {
		return d, false
	}
	head := fallbackHead
	if state, err := h.readAgentReviewPR(ctx, client, pr); err != nil {
		slog.Warn("agent-review: read pull request failed", "pr_id", uuidToString(pr.ID), "err", err)
	} else {
		labels := append([]string{}, pass.Labels...) // NOT NULL column: nil can only mean empty
		d, head = agentreview.Decide(state, &agentreview.Pass{HeadSHA: pass.HeadSha, BaseSHA: pass.BaseSha, Labels: labels, ReviewerLab: pass.ReviewerLab}), state.HeadSHA
	}
	if !agentReviewSHA.MatchString(head) {
		return d, false
	}
	desc := []rune("v" + agentreview.Version + " " + d.Description)
	if len(desc) > 140 {
		desc = append(desc[:137], '.', '.', '.')
	}
	switch err = client.PostCommitStatus(ctx, pr.InstallationID, pr.RepoOwner, pr.RepoName, head, d.State, agentreview.Context, string(desc)); {
	case errors.Is(err, ghsnapshot.ErrStatusesNotWritable):
		if _, logged := agentReviewNoWrite.LoadOrStore(pr.InstallationID, true); !logged {
			slog.Warn("agent-review: GitHub App lacks statuses:write; posting no status", "installation_id", pr.InstallationID)
		}
	case err != nil:
		slog.Warn("agent-review: post status failed", "pr_id", uuidToString(pr.ID), "err", err)
	}
	return d, err == nil
}

// readAgentReviewPR reads the PR's head, base, labels, changed files (both
// sides of a rename) and commit author labs. A head or base that moves while
// reading, or a list GitHub truncates, is an error.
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
	out := agentreview.PR{Labels: []string{}}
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
	if err == nil && (again.Head != meta.Head || again.Base != meta.Base) {
		err = errors.New("pull request changed while it was read")
	}
	if err != nil {
		return out, err
	}
	out.HeadSHA, out.BaseSHA = meta.Head.SHA, meta.Base.SHA
	for _, l := range meta.Labels {
		out.Labels = append(out.Labels, l.Name)
	}
	for _, f := range files {
		out.Files = append(out.Files, f.Filename, f.Previous)
	}
	names := make([]string, len(commits))
	for i, c := range commits {
		names[i] = c.Commit.Author.Name
	}
	out.AuthorLabs, err = h.agentReviewAuthorLabs(ctx, pr, names)
	return out, err
}

// agentReviewAuthorLabs maps each "<Agent> (Multica)" commit author to the lab
// of the one active workspace agent with that name; anything else is "".
func (h *Handler) agentReviewAuthorLabs(ctx context.Context, pr db.GithubPullRequest, authors []string) ([]string, error) {
	names := make([]string, len(authors))
	for i, a := range authors {
		names[i], _ = strings.CutSuffix(a, " (Multica)")
	}
	rows, err := h.Queries.ListAgentProvidersByName(ctx, db.ListAgentProvidersByNameParams{WorkspaceID: pr.WorkspaceID, Names: names})
	providers := map[string][]string{}
	for _, row := range rows {
		providers[row.Name] = append(providers[row.Name], row.Provider)
	}
	labs := make([]string, len(authors))
	for i, name := range names {
		if name != authors[i] && len(providers[name]) == 1 {
			labs[i] = agentreview.LabForProvider(providers[name][0])
		}
	}
	return labs, err
}

// agentReviewPages appends want items read 100 at a time; a short list is an error.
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

// retryAgentReviews is not implemented yet.
func (h *Handler) retryAgentReviews(ctx context.Context, now time.Time) {}
