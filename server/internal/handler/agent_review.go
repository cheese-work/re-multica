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
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var agentReviewSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
var agentReviewNoWrite sync.Once // the missing statuses:write is logged once per process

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
		writeError(w, http.StatusForbidden, "only an agent run can record a review verdict")
		return
	}
	ctx := r.Context()
	taskID, _ := util.ParseUUID(r.Header.Get("X-Task-ID")) // an invalid ID matches no task
	task, err := h.Queries.GetAgentTask(ctx, taskID)
	if err != nil || uuidToString(task.AgentID) != r.Header.Get("X-Agent-ID") || task.IssueID != issue.ID ||
		(task.Status != "running" && task.Status != "dispatched") {
		writeError(w, http.StatusForbidden, "only an active run on this issue can record a review verdict")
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
		Verdict            string   `json:"verdict"`
		HeadSHA            string   `json:"head_sha"`
		BaseSHA            string   `json:"base_sha"`
		Labels             []string `json:"labels"`
		CleanSessionReason string   `json:"same_lab_clean_session_reason"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() || req.Labels == nil ||
		!agentReviewSHA.MatchString(req.HeadSHA) || !agentReviewSHA.MatchString(req.BaseSHA) {
		writeError(w, http.StatusBadRequest, "body requires head_sha, base_sha and labels; optional same_lab_clean_session_reason")
		return
	}
	if req.Verdict == "" {
		req.Verdict = "PASS"
	}
	board := boardReviewRepo(pr.RepoOwner)
	if req.Verdict != "PASS" && (req.Verdict != "CHANGES" || !board) {
		writeError(w, http.StatusBadRequest, "invalid review verdict")
		return
	}
	if req.CleanSessionReason != "" && (!agentReviewSessionIsFresh(ctx, h.Queries, task, uuidToString(issue.WorkspaceID)) || !task.StartedAt.Valid || strings.TrimSpace(req.CleanSessionReason) == "" || len(req.CleanSessionReason) > 500) {
		writeError(w, http.StatusBadRequest, "same-lab review requires a started fresh-session run and a reason no other lab is available")
		return
	}
	runtime, err := h.Queries.GetAgentRuntimeForWorkspace(ctx, db.GetAgentRuntimeForWorkspaceParams{ID: task.RuntimeID, WorkspaceID: issue.WorkspaceID})
	lab := agentreview.LabForProvider(runtime.Provider)
	if err != nil || lab == "" {
		writeError(w, http.StatusForbidden, "this run's runtime has no known model lab")
		return
	}
	route := readReviewRuntimeState(task)
	if route.Selected && (req.CleanSessionReason != "") != route.Clean {
		writeError(w, http.StatusBadRequest, "review verdict must match the selected review route")
		return
	}
	if req.CleanSessionReason != "" && !route.Clean {
		ws, err := h.Queries.GetWorkspace(ctx, issue.WorkspaceID)
		if err != nil || runtimeFallbackEnabled(ws) {
			writeError(w, http.StatusBadRequest, "same-lab verdict requires an eligible review route")
			return
		}
	}
	// Capture the branch from the same live revisions the reviewer supplied.
	// Without that evidence this record can only match the exact revisions.
	var meta agentReviewPRMeta
	var baseRef string
	var current bool
	if err := h.PRRefresh.Client().GetFreshJSON(ctx, pr.InstallationID, agentReviewPRPath(pr), &meta); err == nil &&
		meta.Head.SHA == req.HeadSHA && meta.Base.SHA == req.BaseSHA {
		baseRef = meta.Base.Ref
		current = meta.Labels != nil && slices.Equal(sortedReviewLabels(meta), sortedLabels(req.Labels))
	}
	if board && !current {
		writeError(w, http.StatusConflict, "review must cover the current head, base and labels")
		return
	}
	record := db.UpsertAgentReviewPassParams{WorkspaceID: issue.WorkspaceID, PullRequestID: pr.ID,
		IssueID: issue.ID, TaskID: task.ID, ReviewerAgentID: task.AgentID, ReviewerLab: lab, HeadSha: req.HeadSHA,
		BaseSha: req.BaseSHA, BaseRef: baseRef, Labels: req.Labels, CleanSessionReason: req.CleanSessionReason}
	if err := h.storeReviewVerdict(ctx, record, req.Verdict, runtime.Provider, recordedReviewModel(ctx, h.Queries, task, pr.WorkspaceID), board); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to record review verdict")
		return
	}
	d, posted := h.evaluateAgentReview(ctx, pr, pr.HeadSha)
	writeJSON(w, http.StatusOK, map[string]any{"reviewer_lab": lab, "state": d.State, "description": d.Description, "posted": posted})
}

// The daemon receipt describes the actual provider launch, including a cold retry
// after failed resume. ForceFreshSession is only an enqueue compatibility flag.
func agentReviewSessionIsFresh(ctx context.Context, q *db.Queries, task db.AgentTaskQueue, workspaceID string) bool {
	row, err := q.GetTaskContextReceipt(ctx, task.ID)
	if err != nil || uuidToString(row.WorkspaceID) != workspaceID {
		return false
	}
	var receipt struct {
		SchemaVersion  int   `json:"schema_version"`
		ResumedSession *bool `json:"resumed_session"`
	}
	return json.Unmarshal(row.Receipt, &receipt) == nil && receipt.SchemaVersion >= 1 &&
		receipt.ResumedSession != nil && !*receipt.ResumedSession
}

// cleanReviewModel is the model of a proven fresh session, or "" without proof.
func cleanReviewModel(ctx context.Context, q *db.Queries, task db.AgentTaskQueue, workspaceID pgtype.UUID) string {
	if !agentReviewSessionIsFresh(ctx, q, task, uuidToString(workspaceID)) {
		return ""
	}
	return recordedReviewModel(ctx, q, task, workspaceID)
}

func recordedReviewModel(ctx context.Context, q *db.Queries, task db.AgentTaskQueue, workspaceID pgtype.UUID) string {
	row, err := q.GetTaskContextReceipt(ctx, task.ID)
	var receipt struct {
		Model string `json:"model"`
	}
	if err != nil || row.WorkspaceID != workspaceID || json.Unmarshal(row.Receipt, &receipt) != nil {
		return ""
	}
	return strings.TrimSpace(receipt.Model)
}

// evaluateAgentReview handles a new event: it saves the retry intent, then posts the status; callers check the flag.
func (h *Handler) evaluateAgentReview(ctx context.Context, pr db.GithubPullRequest, fallbackHead string) (agentreview.Decision, bool) {
	// Commit recovery intent before any forge I/O. A cancelled request or an
	// expired evaluation cannot lose this retry.
	if !h.queueAgentReviewRetry(ctx, pr) {
		return agentreview.Decision{State: agentreview.StatePending, Description: "Review retry could not be saved"}, false
	}
	return h.postAgentReview(ctx, pr, fallbackHead)
}

// postAgentReview posts the agent-review status on the head of a PR with a PASS, one PR at a time. An unlinked
// PASS turns pending and is dropped; an unreadable PR turns fallbackHead pending until the next event.
func (h *Handler) postAgentReview(ctx context.Context, pr db.GithubPullRequest, fallbackHead string) (agentreview.Decision, bool) {
	d := agentreview.Decision{State: agentreview.StatePending, Description: "Pull request state unreadable; no decision"}
	client := h.PRRefresh.Client()
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return d, false
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('agent-review:' || $1::text, 0))", pr.ID)
	q := h.Queries.WithTx(tx)
	record, perr := q.GetRecordedAgentReview(ctx, db.GetRecordedAgentReviewParams{WorkspaceID: pr.WorkspaceID, PullRequestID: pr.ID})
	pass := record.AgentReviewPass
	linked, lerr := q.ListIssueIDsForPullRequest(ctx, pr.ID)
	bound, berr := q.ListGitHubInstallationsByInstallationID(ctx, pr.InstallationID)
	if errors.Join(err, perr, lerr, berr) != nil || !client.Enabled() {
		return d, false
	}
	readFailed := false
	head, unlinked := fallbackHead, !slices.Contains(linked, pass.IssueID)
	switch {
	case unlinked:
		// Persist revocation even if GitHub rejects the status write. Relinking
		// must require a fresh review instead of resurrecting this PASS.
		if _, err := h.DB.Exec(ctx, "UPDATE agent_review_pass SET head_sha = '' WHERE workspace_id = $1 AND pull_request_id = $2", pr.WorkspaceID, pr.ID); err != nil {
			return d, false
		}
		d.Description = "PASS issue unlinked from this pull request; review again"
	case len(bound) != 1 || bound[0].WorkspaceID != pr.WorkspaceID:
		d.Description = "GitHub App bound to several workspaces or another workspace; no decision"
	default:
		d, head, readFailed = h.decideRecordedReview(ctx, q, pr, record, head)
	}

	if boardReviewRepo(pr.RepoOwner) && d.State != agentreview.StateSuccess {
		slog.Info("agent-review: review not passed", "repo", pr.RepoOwner+"/"+pr.RepoName, "pr_number", pr.PrNumber, "state", d.State, "reason", d.Description)
	}
	if !agentReviewSHA.MatchString(head) {
		return d, false
	}
	desc := fmt.Sprintf("v%s %.132s", agentreview.Version, d.Description) // GitHub allows 140 characters
	if boardReviewRepo(pr.RepoOwner) {
		// Keep provenance and decision details on the board side of the integration.
		desc = "Review pending"
		switch d.State {
		case agentreview.StateSuccess:
			desc = "Review passed"
		case agentreview.StateFailure:
			desc = "Review blocked"
		}
	}
	path := fmt.Sprintf("/repos/%s/%s/statuses/%s", url.PathEscape(pr.RepoOwner), url.PathEscape(pr.RepoName), head)
	// Multiple PRs may share a head commit. Bind this status to its PR.
	targetURL := fmt.Sprintf("https://github.com/%s/%s/pull/%d", url.PathEscape(pr.RepoOwner), url.PathEscape(pr.RepoName), pr.PrNumber)
	key := head + " " + d.State + " " + desc + " " + targetURL
	posted := false
	lastKey := pass.LastStatusKey
	if key != lastKey {
		// GitHub may accept a write whose response is lost, so forget the saved
		// status first; only a confirmed write saves a new one.
		if _, uerr := h.DB.Exec(ctx, "UPDATE agent_review_pass SET last_status_key = '' WHERE workspace_id = $1 AND pull_request_id = $2", pr.WorkspaceID, pr.ID); uerr != nil {
			return d, false
		}
		lastKey = ""
		err = client.PostCommitStatus(ctx, pr.InstallationID, path, d.State, agentreview.Context, desc, targetURL)
		posted = err == nil
		if errors.Is(err, ghsnapshot.ErrStatusesNotWritable) {
			agentReviewNoWrite.Do(func() { slog.Warn("agent-review: GitHub App lacks statuses:write; posting no status") })
		} else if err != nil {
			slog.Warn("agent-review: post status failed", "pr_id", uuidToString(pr.ID), "err", err)
		}
	}
	if posted {
		lastKey = key
	}
	// Only I/O failures need a sweep. A stale but readable PASS waits for a
	// real event or a new review. Identical successful posts are never repeated.
	// An event that arrived meanwhile moved the generation: its retry stays due.
	if _, uerr := h.DB.Exec(ctx, `UPDATE agent_review_pass SET last_status_key = $3,
 retry_at = CASE WHEN generation <> $5 THEN retry_at WHEN $4 THEN now() + least(3600, 60 * power(2, least(retry_attempts, 6))) * interval '1 second' ELSE 'infinity'::timestamptz END,
 retry_attempts = CASE WHEN generation <> $5 THEN retry_attempts WHEN $4 THEN least(retry_attempts + 1, 6) ELSE 0 END
 WHERE workspace_id = $1 AND pull_request_id = $2`, pr.WorkspaceID, pr.ID, lastKey, err != nil || readFailed, pass.Generation); uerr != nil {
		slog.Warn("agent-review: save evaluation failed", "pr_id", uuidToString(pr.ID), "err", uerr)
		return d, false
	}
	return d, posted && err == nil
}

// queueAgentReviewRetry marks the PASS due on a detached context without the
// evaluation lock, which is held during GitHub calls: an event is never dropped.
func (h *Handler) queueAgentReviewRetry(ctx context.Context, pr db.GithubPullRequest) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := h.DB.Exec(ctx, "UPDATE agent_review_pass SET retry_at = now(), retry_attempts = 0, generation = generation + 1 WHERE workspace_id = $1 AND pull_request_id = $2", pr.WorkspaceID, pr.ID)
	if err != nil {
		slog.Warn("agent-review: save retry failed", "pr_id", uuidToString(pr.ID), "err", err)
	}
	return err == nil
}

// agentReviewSource is what GitHub says about a pull request. Commits proven to
// be clean merges of the base have no author entry.
type agentReviewSource struct {
	meta                    agentReviewPRMeta
	files, authors, shas    []string
	authoredAt, committedAt []pgtype.Timestamptz
	refused                 bool // an App merge commit could not be proven clean
	previousReviewProven    bool
}

type agentReviewPRMeta struct {
	Head, Base struct{ SHA, Ref string }
	Labels     []struct{ Name string }
	Commits    int `json:"commits"`
	Changed    int `json:"changed_files"`
}

func agentReviewRepoPath(pr db.GithubPullRequest) string {
	return fmt.Sprintf("/repos/%s/%s", url.PathEscape(pr.RepoOwner), url.PathEscape(pr.RepoName))
}

func agentReviewPRPath(pr db.GithubPullRequest) string {
	return fmt.Sprintf("%s/pulls/%d", agentReviewRepoPath(pr), pr.PrNumber)
}

// readAgentReviewPR reads head, base, labels (null stays unknown), every changed path and author labs;
// state that moves while reading, or a list GitHub truncates, is an error.
func (h *Handler) readAgentReviewPR(ctx context.Context, client *ghsnapshot.Client, pr db.GithubPullRequest) (agentreview.PR, error) {
	return h.readAgentReviewPRForPass(ctx, client, pr, db.AgentReviewPass{})
}

func (h *Handler) readAgentReviewPRForPass(ctx context.Context, client *ghsnapshot.Client, pr db.GithubPullRequest, pass db.AgentReviewPass) (agentreview.PR, error) {
	source, err := readAgentReviewSourceWithPass(ctx, client, pr, nil, pass)
	if err != nil {
		return agentreview.PR{}, err
	}
	return h.resolveAgentReviewSource(ctx, pr, source)
}

// readAgentReviewSource reuses what kept holds for the exact head and base. Every
// call reads the live pull request first.
func readAgentReviewSource(ctx context.Context, client *ghsnapshot.Client, pr db.GithubPullRequest, kept *reviewEvidenceStore) (agentReviewSource, error) {
	return readAgentReviewSourceWithPass(ctx, client, pr, kept, db.AgentReviewPass{})
}

func readAgentReviewSourceWithPass(ctx context.Context, client *ghsnapshot.Client, pr db.GithubPullRequest, kept *reviewEvidenceStore, pass db.AgentReviewPass) (agentReviewSource, error) {
	repoPath := agentReviewRepoPath(pr)
	path := agentReviewPRPath(pr)
	var meta, again agentReviewPRMeta
	var files []struct {
		Filename string `json:"filename"`
		Previous string `json:"previous_filename"`
	}
	var commits []agentReviewCommit
	var out agentReviewSource
	err := client.GetFreshJSON(ctx, pr.InstallationID, path, &meta)
	if err == nil {
		if source, ok := kept.confirm(pr.ID, meta); ok {
			return source, nil
		}
		err = agentReviewPages(ctx, client, pr, path+"/files", meta.Changed, &files)
	}
	if err == nil {
		err = agentReviewPages(ctx, client, pr, path+"/commits", meta.Commits, &commits)
	}
	if err != nil {
		return out, err
	}
	authors := make([]string, 0, len(commits))
	authoredAt := make([]pgtype.Timestamptz, 0, len(commits))
	committedAt := make([]pgtype.Timestamptz, 0, len(commits))
	var proofErr error
	read := func(ctx context.Context, suffix string, data any) error {
		if proofErr == nil {
			proofErr = client.GetFreshJSON(ctx, pr.InstallationID, repoPath+suffix, data)
		}
		return proofErr
	}
	var carried map[string]struct{}
	if !boardReviewRepo(pr.RepoOwner) && pass.BaseRef != "" && pass.BaseRef == meta.Base.Ref &&
		(pass.HeadSha != meta.Head.SHA || pass.BaseSha != meta.Base.SHA) {
		carried = agentReviewCarryPass(ctx, read, commits, pass.HeadSha, pass.BaseSha, meta.Head.SHA, meta.Base.SHA)
		if proofErr != nil {
			return out, proofErr
		}
	}
	var botLogin string
	for _, commit := range commits {
		if _, clean := carried[commit.SHA]; clean {
			continue
		}
		name := commit.Commit.Author.Name
		if commit.Author.Type == "Bot" && commit.Author.Login == name && len(commit.Parents) == 2 {
			if botLogin == "" {
				botLogin = displayGitHubBotLogin(ctx)
			}
			key := reviewMergeKey{pr.ID, commit.SHA, meta.Base.SHA}
			clean, known := kept.merge(key)
			if !known && botLogin != "" && name == botLogin {
				clean = agentReviewCleanBaseMerge(ctx, read, commit, meta.Base.SHA)
				if proofErr != nil {
					return out, proofErr
				}
				kept.keepMerge(key, clean)
			}
			if clean {
				continue
			}
			out.refused = true
		}
		authors = append(authors, name)
		out.shas = append(out.shas, commit.SHA)
		authorDate, committerDate := commit.Commit.Author.Date, commit.Commit.Committer.Date
		authoredAt = append(authoredAt, pgtype.Timestamptz{Time: authorDate, Valid: !authorDate.IsZero()})
		committedAt = append(committedAt, pgtype.Timestamptz{Time: committerDate, Valid: !committerDate.IsZero()})
	}
	err = client.GetFreshJSON(ctx, pr.InstallationID, path, &again)
	if err == nil && ((again.Labels == nil) != (meta.Labels == nil) || again.Head != meta.Head || again.Base != meta.Base || !slices.Equal(again.Labels, meta.Labels)) {
		err = errors.New("pull request changed while it was read")
	}
	if err != nil {
		return out, err
	}
	for _, f := range files {
		out.files = append(out.files, f.Filename, f.Previous)
	}
	out.meta, out.authors, out.authoredAt, out.committedAt = meta, authors, authoredAt, committedAt
	out.previousReviewProven = carried != nil
	kept.keep(pr.ID, out)
	return out, nil
}

// resolveAgentReviewSource adds the author labs the recorded runs prove now.
func (h *Handler) resolveAgentReviewSource(ctx context.Context, pr db.GithubPullRequest, source agentReviewSource) (agentreview.PR, error) {
	out := agentreview.PR{HeadSHA: source.meta.Head.SHA, BaseSHA: source.meta.Base.SHA,
		BaseRef: source.meta.Base.Ref, Files: slices.Clone(source.files), PreviousReviewProven: source.previousReviewProven}
	if source.meta.Labels != nil {
		out.Labels = []string{}
	}
	for _, l := range source.meta.Labels {
		out.Labels = append(out.Labels, l.Name)
	}
	authors := source.authors
	// Resolve each commit independently. One matched commit cannot supply
	// evidence for another, even when the author names are identical.
	rows, err := h.Queries.ListPullRequestAuthorProviders(ctx, db.ListPullRequestAuthorProvidersParams{
		PullRequestID: pr.ID, WorkspaceID: pr.WorkspaceID, Authors: authors, AuthoredAt: source.authoredAt, CommittedAt: source.committedAt,
	})
	if err != nil {
		return out, err
	}
	canonical := slices.Clone(authors)
	labs := make([][]string, len(authors))
	models := make([][]string, len(authors))
	fallback := make([]bool, len(authors))
	for _, row := range rows {
		index := row.CommitIndex - 1 // SQL ordinality is one-based.
		canonical[index] = row.CanonicalAuthor
		fallback[index] = row.WorkspaceFallback
		labs[index] = append(labs[index], agentreview.LabForProvider(row.Provider))
		models[index] = append(models[index], row.Model)
	}
	if strings.EqualFold(pr.RepoOwner, "tevo-studio") {
		var neutralSHAs []string
		for i, name := range authors {
			if name == neutralTevoAuthor && i < len(source.shas) && agentReviewSHA.MatchString(source.shas[i]) {
				neutralSHAs = append(neutralSHAs, source.shas[i])
			}
		}
		if len(neutralSHAs) != 0 {
			proved, err := h.tevoCommitAuthors(ctx, pr, neutralSHAs)
			if err != nil {
				return out, err
			}
			for i, name := range authors {
				if name != neutralTevoAuthor || i >= len(source.shas) {
					continue
				}
				for _, author := range proved[source.shas[i]] {
					canonical = append(canonical, author.name)
					labs[i] = append(labs[i], author.lab)
					models[i] = append(models[i], author.model)
				}
			}
		}
	}
	out.AuthorNames = canonical
	for i, commitLabs := range labs {
		if fallback[i] {
			lab := commitLabs[0]
			for _, other := range commitLabs[1:] {
				if lab != other {
					lab = ""
					break
				}
			}
			out.AuthorLabs = append(out.AuthorLabs, lab)
			out.AuthorModels = append(out.AuthorModels, "")
			continue
		}
		if len(commitLabs) == 0 {
			out.AuthorLabs = append(out.AuthorLabs, "")
			out.AuthorModels = append(out.AuthorModels, "")
			continue
		}
		out.AuthorLabs = append(out.AuthorLabs, commitLabs...)
		out.AuthorModels = append(out.AuthorModels, models[i]...)
	}
	return out, err
}

// agentReviewPages appends want items, 100 per page; a short list is an error.
func agentReviewPages[T any](ctx context.Context, client *ghsnapshot.Client, pr db.GithubPullRequest, path string, want int, all *[]T) error {
	for page := 1; len(*all) < want; page++ {
		var batch []T
		if err := client.GetFreshJSON(ctx, pr.InstallationID, fmt.Sprintf("%s?per_page=100&page=%d", path, page), &batch); err != nil {
			return err
		}
		if len(batch) == 0 {
			return fmt.Errorf("github listed %d of %d items at %s", len(*all), want, path)
		}
		*all = append(*all, batch...)
	}
	return nil
}
