package handler

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func boardReviewRepo(owner string) bool { return strings.EqualFold(owner, "tevo-studio") }

func sortedLabels(labels []string) []string {
	out := slices.Clone(labels)
	slices.Sort(out)
	return out
}

func sortedReviewLabels(meta agentReviewPRMeta) []string {
	out := make([]string, 0, len(meta.Labels))
	for _, label := range meta.Labels {
		out = append(out, label.Name)
	}
	slices.Sort(out)
	return out
}

func (h *Handler) storeReviewVerdict(ctx context.Context, params db.UpsertAgentReviewPassParams, verdict, provider, model string, board bool) error {
	if !board {
		_, err := h.Queries.UpsertAgentReviewPass(ctx, params)
		return err
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := h.Queries.WithTx(tx)
	var changesHead string
	if verdict == "CHANGES" {
		// Older servers must see a revoked PASS even if the database stays upgraded.
		changesHead, params.HeadSha = params.HeadSha, ""
	}
	pass, err := q.UpsertAgentReviewPass(ctx, params)
	if err != nil {
		return err
	}
	if err := q.UpsertAgentReviewVerdict(ctx, db.UpsertAgentReviewVerdictParams{
		WorkspaceID: pass.WorkspaceID, PullRequestID: pass.PullRequestID, ReviewedAt: pass.CreatedAt,
		ChangesHeadSha: changesHead, ReviewerProvider: provider, ReviewerModel: model,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (h *Handler) decideRecordedReview(ctx context.Context, q *db.Queries, pr db.GithubPullRequest, record db.GetRecordedAgentReviewRow, fallbackHead string) (agentreview.Decision, string, bool) {
	pass := record.AgentReviewPass
	pending := func(reason, head string, retry bool) (agentreview.Decision, string, bool) {
		return agentreview.Decision{State: agentreview.StatePending, Description: reason}, head, retry
	}
	state, err := h.readAgentReviewPRForPass(ctx, h.PRRefresh.Client(), pr, pass)
	if err != nil {
		return pending("Pull request state unreadable; no decision", fallbackHead, true)
	}
	head := state.HeadSHA
	if boardReviewRepo(pr.RepoOwner) {
		if record.VerdictHeadSha != head || pass.BaseSha != state.BaseSHA || state.Labels == nil ||
			!slices.Equal(sortedLabels(pass.Labels), sortedLabels(state.Labels)) {
			return pending("Review covers another head, base or label set; review again", head, false)
		}
		if record.ReviewerModel == "" || agentreview.LabForModel(record.ReviewerModel) != pass.ReviewerLab ||
			agentreview.LabForProvider(record.ReviewerProvider) != pass.ReviewerLab ||
			len(state.AuthorModels) == 0 || slices.ContainsFunc(state.AuthorModels, func(model string) bool {
			return agentreview.LabForModel(model) == ""
		}) {
			return pending("Author or reviewer provenance missing; no decision", head, false)
		}
	}
	reviewer, err := q.GetAgent(ctx, pass.ReviewerAgentID)
	if err != nil {
		return pending("Reviewer identity unreadable; no decision", head, false)
	}
	var model string
	var routed bool
	if pass.CleanSessionReason != "" {
		task, err := q.GetAgentTask(ctx, pass.TaskID)
		if err != nil {
			return pending("Reviewer run unreadable; no decision", head, false)
		}
		routed, model = readReviewRuntimeState(task).Clean, cleanReviewModel(ctx, q, task, pr.WorkspaceID)
	}
	decision := agentreview.Decide(state, &agentreview.Pass{
		HeadSHA: record.VerdictHeadSha, BaseSHA: pass.BaseSha, BaseRef: pass.BaseRef, Labels: append([]string{}, pass.Labels...),
		ReviewerLab: pass.ReviewerLab, ReviewerName: reviewer.Name + " (Multica)",
		SameLabCleanSession: pass.CleanSessionReason != "", ReviewerModel: model, RoutedCleanSession: routed,
	})
	if record.Verdict == "CHANGES" && decision.State == agentreview.StateSuccess {
		decision.State = agentreview.StateFailure
		decision.Description = "Reviewer requested changes"
	}
	return decision, head, false
}

// ReadBoardAgentReview evaluates the current issue record and live forge state
// without relying on a previously published commit status.
func (h *Handler) ReadBoardAgentReview(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	params := r.URL.Query()
	owner, repo, _ := strings.Cut(params.Get("repo"), "/")
	number, err := strconv.ParseInt(params.Get("number"), 10, 32)
	if !boardReviewRepo(owner) || repo == "" || err != nil || number < 1 {
		writeError(w, http.StatusBadRequest, "expected a board-reviewed repository and pull request number")
		return
	}
	ctx := r.Context()
	d := agentreview.Decision{State: agentreview.StatePending, Description: "No current board review"}
	writeDecision := func() { writeJSON(w, http.StatusOK, map[string]string{"state": d.State, "description": d.Description}) }
	if !featureflags.AgentReviewStatusEnabled(ctx, h.FeatureFlags) || !h.PRRefresh.Client().Enabled() {
		writeDecision()
		return
	}
	pr, err := h.Queries.GetGitHubPullRequest(ctx, db.GetGitHubPullRequestParams{
		WorkspaceID: issue.WorkspaceID, RepoOwner: owner, RepoName: repo, PrNumber: int32(number),
	})
	if err != nil {
		writeDecision()
		return
	}
	key := db.GetRecordedAgentReviewParams{WorkspaceID: issue.WorkspaceID, PullRequestID: pr.ID}
	record, err := h.Queries.GetRecordedAgentReview(ctx, key)
	pass := record.AgentReviewPass
	linked, linkErr := h.Queries.ListIssueIDsForPullRequest(ctx, pr.ID)
	bound, bindErr := h.Queries.ListGitHubInstallationsByInstallationID(ctx, pr.InstallationID)
	if err != nil || linkErr != nil || bindErr != nil || !slices.Contains(linked, issue.ID) ||
		pass.IssueID != issue.ID || len(bound) != 1 || bound[0].WorkspaceID != issue.WorkspaceID ||
		record.VerdictHeadSha != params.Get("head") || pass.BaseSha != params.Get("base") {
		writeDecision()
		return
	}
	d, _, _ = h.decideRecordedReview(ctx, h.Queries, pr, record, pr.HeadSha)
	// Reject a concurrent verdict, revocation or unlink while reading GitHub.
	latest, err := h.Queries.GetRecordedAgentReview(ctx, key)
	linked, linkErr = h.Queries.ListIssueIDsForPullRequest(ctx, pr.ID)
	if err != nil || linkErr != nil || latest.AgentReviewPass.Generation != pass.Generation || latest.VerdictHeadSha != record.VerdictHeadSha || !slices.Contains(linked, issue.ID) {
		d = agentreview.Decision{State: agentreview.StatePending, Description: "Board review changed while reading"}
	}
	if d.State == agentreview.StatePending {
		writeDecision()
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"state": d.State, "description": d.Description, "verdict": record.Verdict,
		"repo": pr.RepoOwner + "/" + pr.RepoName, "number": pr.PrNumber,
		"head": record.VerdictHeadSha, "base": pass.BaseSha, "labels": pass.Labels, "reviewed_at": pass.CreatedAt.Time,
		"reviewer_agent_id": uuidToString(pass.ReviewerAgentID), "reviewer_run_id": uuidToString(pass.TaskID),
		"reviewer_lab": pass.ReviewerLab, "reviewer_provider": record.ReviewerProvider, "reviewer_model": record.ReviewerModel,
	})
}
