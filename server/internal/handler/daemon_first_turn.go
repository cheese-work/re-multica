package handler

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// maxFirstTurnIssueBytes bounds the issue record a claim carries. The record
// lands in the per-turn prompt, which some runtimes receive on the command
// line, and Windows caps a whole command line at 32K characters. A larger
// record (a long description, a large source context) is left to the agent's
// own read, as before.
const maxFirstTurnIssueBytes = 16 << 10

// firstTurnIssueBudget caps total time spent assembling optional
// first_turn_issue records across an entire claim request (single or batch).
// Leaving headroom below the request deadline guarantees that a slow collab
// flush or optional read never starves remaining tasks or claim finalization.
var (
	firstTurnIssueBudget          = 250 * time.Millisecond
	firstTurnIssueRequestHeadroom = 500 * time.Millisecond
)

type firstTurnBudgetKey struct{}

type firstTurnBudget struct {
	once     sync.Once
	duration time.Duration
	deadline time.Time
}

func (b *firstTurnBudget) resolve(parent context.Context) (time.Time, bool) {
	b.once.Do(func() {
		b.deadline = time.Now().Add(b.duration)
	})
	deadline := b.deadline
	if reqDeadline, ok := parent.Deadline(); ok {
		capped := reqDeadline.Add(-firstTurnIssueRequestHeadroom)
		if capped.Before(deadline) {
			deadline = capped
		}
	}
	return deadline, deadline.After(time.Now())
}

// withFirstTurnIssueBudget attaches a shared optional-read budget to a claim
// request so all tasks in a batch share one bounded window starting at the
// first eligible first-turn attempt, while always preserving headroom below
// the request deadline.
func withFirstTurnIssueBudget(r *http.Request) *http.Request {
	budget := &firstTurnBudget{duration: firstTurnIssueBudget}
	return r.WithContext(context.WithValue(r.Context(), firstTurnBudgetKey{}, budget))
}

func firstTurnIssueContext(parent context.Context) (context.Context, context.CancelFunc, bool) {
	if parent.Err() != nil {
		return nil, nil, false
	}
	budget, ok := parent.Value(firstTurnBudgetKey{}).(*firstTurnBudget)
	if !ok || budget == nil {
		budget = &firstTurnBudget{duration: firstTurnIssueBudget}
	}
	deadline, valid := budget.resolve(parent)
	if !valid {
		return nil, nil, false
	}
	ctx, cancel := context.WithDeadline(parent, deadline)
	return ctx, cancel, true
}

// Issue claims share one optional, claim-time pack, including resumes and wakeups.
func claimNeedsFirstTurnIssue(r *http.Request, task *db.AgentTaskQueue, resp *AgentTaskResponse) bool {
	return requestHasClientCapability(r, protocol.DaemonCapabilityFirstTurnIssueV2) &&
		task.IssueID.Valid && !task.ChatSessionID.Valid && !task.AutopilotRunID.Valid && !task.DocID.Valid
}

// Preserve the main-branch eligibility and payload when rollout is off.
func legacyClaimNeedsFirstTurnIssue(r *http.Request, task *db.AgentTaskQueue, resp *AgentTaskResponse) bool {
	return requestHasClientCapability(r, protocol.DaemonCapabilityFirstTurnIssueV1) &&
		task.IssueID.Valid && !task.TriggerCommentID.Valid && len(task.CoalescedCommentIds) == 0 &&
		!task.ChatSessionID.Valid && !task.AutopilotRunID.Valid && !task.DocID.Valid &&
		resp.WakeupID == "" && resp.PriorSessionID == "" && resp.PriorWorkDir == "" && !resp.PriorSessionResumeUnavailable
}

func (h *Handler) firstTurnHasComments(ctx context.Context, issue db.Issue) bool {
	comments, err := h.Queries.ListCommentsForIssue(ctx, db.ListCommentsForIssueParams{IssueID: issue.ID, WorkspaceID: issue.WorkspaceID, Limit: 1})
	return err != nil || len(comments) > 0
}

// firstTurnIssue uses the run's visibility and the existing detail renderer.
// Any unavailable read or exhausted budget falls back to the ordinary CLI reads.
func (h *Handler) firstTurnIssue(r *http.Request, task *db.AgentTaskQueue, origIssue db.Issue, anchor *resumedRunAnchor) (json.RawMessage, db.Issue) {
	budgetCtx, cancel, ok := firstTurnIssueContext(r.Context())
	if !ok {
		return nil, origIssue
	}
	defer cancel()
	expanded := featureflags.IssueStartPackEnabled(r.Context(), h.FeatureFlags)
	if !expanded && h.firstTurnHasComments(budgetCtx, origIssue) {
		return nil, origIssue
	}

	hidden, err := h.hiddenProjectsForAgentRun(budgetCtx, origIssue.WorkspaceID, uuidToString(task.AgentID), uuidToString(task.ID))
	if err != nil || !hidden.CanSeeProject(origIssue.ProjectID) {
		return nil, origIssue
	}

	hadCollab := h.issueCollab(budgetCtx) != nil
	issue, flushOK := h.flushIssueDescriptionForFirstTurn(budgetCtx, origIssue)
	if !flushOK {
		return nil, origIssue
	}
	if hadCollab {
		// Re-verify access and comment emptiness against the reloaded row after
		// the network flush so concurrent moves to restricted projects, access
		// revocations, or new comments fail closed.
		hidden, err = h.hiddenProjectsForAgentRun(budgetCtx, issue.WorkspaceID, uuidToString(task.AgentID), uuidToString(task.ID))
		if err != nil || !hidden.CanSeeProject(issue.ProjectID) {
			return nil, origIssue
		}

		if !expanded && h.firstTurnHasComments(budgetCtx, issue) {
			return nil, origIssue
		}
	}

	// The claim request is the daemon's, not the agent's. The detail's
	// blocker projection resolves the reader's hidden projects from its
	// blocker viewer's requestReads, so seed those with the run's and make
	// that the viewer.
	reads := &requestReads{}
	reads.hidden().set(issue.WorkspaceID, hidden)
	agentRead := r.WithContext(context.WithValue(budgetCtx, requestReadsKey{}, reads))
	agentRead = agentRead.WithContext(context.WithValue(agentRead.Context(), blockerViewerKey{}, agentRead))

	detail, err := h.issueDetailResponse(agentRead, issue, hidden, allIssueDetailReadNeeds(), attachmentURLModeStable)
	if err != nil || budgetCtx.Err() != nil {
		return nil, origIssue
	}
	if expanded {
		pinned, err := h.pinnedCommentResponses(agentRead, issue)
		if err != nil {
			return nil, origIssue
		}
		detail.PinnedComments = &pinned
	}
	issueJSON, err := json.Marshal(projectIssueDetailPayload(detail, nil, true))
	if err != nil {
		return nil, origIssue
	}
	if !expanded {
		if len(issueJSON) > maxFirstTurnIssueBytes || budgetCtx.Err() != nil {
			return nil, origIssue
		}
		return issueJSON, issue
	}
	pack, err := h.firstTurnPack(budgetCtx, task, issue, issueJSON, anchor)
	if err != nil || budgetCtx.Err() != nil {
		return nil, origIssue
	}
	current, err := h.Queries.GetIssue(budgetCtx, issue.ID)
	if err != nil || current.ProjectID != issue.ProjectID {
		return nil, origIssue
	}
	visible, err := h.hiddenProjectsForAgentRun(budgetCtx, issue.WorkspaceID, uuidToString(task.AgentID), uuidToString(task.ID))
	if err != nil || !visible.CanSeeProject(current.ProjectID) {
		return nil, origIssue
	}
	encoded := fitFirstTurnPackContext(budgetCtx, pack)
	if len(encoded) == 0 || budgetCtx.Err() != nil {
		slog.Debug("claim: start pack over budget; agent reads it", "task_id", uuidToString(task.ID))
		return nil, origIssue
	}
	return encoded, issue
}

type firstTurnPack struct {
	CommentsSince   string            `json:"comments_since,omitempty"`
	Issue           json.RawMessage   `json:"issue"`
	Comments        []json.RawMessage `json:"comments"`
	PullRequests    []map[string]any  `json:"pull_requests"`
	Wakeups         json.RawMessage   `json:"open_wakeups"`
	ActiveRuns      json.RawMessage   `json:"active_runs"`
	ReadAt          string            `json:"read_at"`
	DroppedComments int               `json:"dropped_comments"`
	protected       []bool
}

// All member comments are protected, a conservative superset of owner comments.
// If protected content alone exceeds the cap, omit the pack, never truncate it.
func fitFirstTurnPack(p firstTurnPack) json.RawMessage {
	return fitFirstTurnPackContext(context.Background(), p)
}

func fitFirstTurnPackContext(ctx context.Context, p firstTurnPack) json.RawMessage {
	if ctx.Err() != nil {
		return nil
	}
	// Encode metadata separately; each comment is measured once, never the full history.
	comments := p.Comments
	p.Comments = []json.RawMessage{}
	base, err := json.Marshal(p)
	if err != nil {
		return nil
	}
	sizes := make([]int, len(comments))
	total := len(base)
	for i, c := range comments {
		if ctx.Err() != nil {
			return nil
		}
		encoded, err := json.Marshal(c)
		if err != nil {
			return nil
		}
		sizes[i] = len(encoded) + 1
		total += sizes[i]
	}
	if len(comments) > 0 {
		total--
	}
	kept := make([]json.RawMessage, 0, len(comments))
	for i, c := range comments {
		if ctx.Err() != nil {
			return nil
		}
		// Reserve the exact decimal width of the prospective drop count.
		width := len(strconv.Itoa(p.DroppedComments)) - len(strconv.Itoa(0))
		if total+width > maxFirstTurnIssueBytes && i < len(p.protected) && !p.protected[i] {
			total -= sizes[i]
			p.DroppedComments++
		} else {
			kept = append(kept, c)
		}
	}
	p.Comments = kept
	encoded, err := json.Marshal(p)
	if err != nil || len(encoded) > maxFirstTurnIssueBytes || ctx.Err() != nil {
		return nil
	}
	return encoded
}

func (h *Handler) firstTurnPack(ctx context.Context, task *db.AgentTaskQueue, issue db.Issue, issueJSON json.RawMessage, anchor *resumedRunAnchor) (firstTurnPack, error) {
	p := firstTurnPack{Issue: issueJSON, Comments: []json.RawMessage{}, PullRequests: []map[string]any{}}
	// Only an adopted session can supply prior conversational memory.
	var since pgtype.Timestamptz
	if anchor != nil {
		since = anchor.StartedAt
		if since.Valid {
			p.CommentsSince = since.Time.UTC().Format(time.RFC3339Nano)
		}
	}
	rows, err := h.DB.Query(ctx, `
 WITH triggers AS (SELECT comment_thread_root_id(id) AS root FROM comment
 WHERE workspace_id=$1 AND issue_id=$2 AND (id=$4 OR id=ANY($5::uuid[])))
 SELECT jsonb_build_object('id',c.id,'parent_id',c.parent_id,'author_type',c.author_type,
 'author_id',c.author_id,'content',c.content,'created_at',c.created_at,'updated_at',c.updated_at,
 'resolved_at',c.resolved_at,'attachments',(SELECT coalesce(jsonb_agg(jsonb_build_object('id',f.id,'filename',f.filename)),'[]'::jsonb) FROM attachment f WHERE f.comment_id=c.id AND f.workspace_id=c.workspace_id),'reply_count',(SELECT count(*) FROM comment r WHERE r.parent_id=c.id)),
 coalesce(c.pinned_at IS NOT NULL OR c.author_type='member' OR c.id=$4 OR c.id=ANY($5::uuid[]),false)
 FROM comment c WHERE c.workspace_id=$1 AND c.issue_id=$2 AND c.deleted_at IS NULL
 AND ($3::timestamptz IS NULL OR c.created_at>=$3 OR c.updated_at>=$3 OR c.pinned_at IS NOT NULL
 OR comment_thread_root_id(c.id) IN (SELECT root FROM triggers))
 ORDER BY c.created_at,c.id`, issue.WorkspaceID, issue.ID, since, task.TriggerCommentID, task.CoalescedCommentIds)
	if err != nil {
		return p, err
	}
	for rows.Next() {
		var raw json.RawMessage
		var protected bool
		if err := rows.Scan(&raw, &protected); err != nil {
			rows.Close()
			return p, err
		}
		p.Comments = append(p.Comments, raw)
		p.protected = append(p.protected, protected)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return p, err
	}
	prs, err := h.Queries.ListPullRequestsByIssue(ctx, issue.ID)
	if err != nil {
		return p, err
	}
	for _, pr := range prs {
		// Never present checks from another head as current. Labels and reviews are
		// read from the stored review receipt, never from live GitHub.
		snapshot := issuePullRequestRowToResponse(pr, true)
		entry := map[string]any{"number": pr.PrNumber, "url": pr.HtmlUrl, "head_sha": pr.HeadSha, "draft": pr.State == "draft", "snapshot": snapshot,
			"snapshot_head_sha": pr.SnapshotHeadSha, "snapshot_fetched_at": timestampToPtr(pr.SnapshotFetchedAt), "labels": nil, "last_pass": nil, "verdict_sha": nil}
		pass, err := h.Queries.GetAgentReviewPass(ctx, db.GetAgentReviewPassParams{WorkspaceID: issue.WorkspaceID, PullRequestID: pr.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return p, err
		}
		if err == nil {
			entry["labels"] = pass.Labels
			entry["last_pass"] = "PASS"
			entry["verdict_sha"] = pass.HeadSha
			entry["verdict_at"] = timestampToString(pass.CreatedAt)
		}
		entry["labels_source"] = "last recorded review; not a live label lookup"
		p.PullRequests = append(p.PullRequests, entry)
	}
	err = h.DB.QueryRow(ctx, `SELECT coalesce(jsonb_agg(jsonb_build_object('id',id,'instruction',instruction,
 'kind',kind,'condition',condition,'next_fire_at',next_fire_at) ORDER BY created_at,id),'[]'::jsonb)
 FROM issue_wakeup WHERE workspace_id=$1 AND issue_id=$2 AND agent_id=$3 AND enabled
 AND (expires_at IS NULL OR expires_at>now())`, issue.WorkspaceID, issue.ID, task.AgentID).Scan(&p.Wakeups)
	if err != nil {
		return p, err
	}
	err = h.DB.QueryRow(ctx, `SELECT coalesce(jsonb_agg(jsonb_build_object('id',id,'agent_id',agent_id,
 'status',status,'started_at',started_at) ORDER BY created_at,id),'[]'::jsonb)
 FROM agent_task_queue WHERE agent_id IN (SELECT id FROM agent WHERE workspace_id=$1) AND issue_id=$2 AND status IN ('queued','dispatched','running')`, issue.WorkspaceID, issue.ID).Scan(&p.ActiveRuns)
	p.ReadAt = time.Now().UTC().Format(time.RFC3339Nano)
	return p, err
}
