package outboundguard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/agentquestion"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

type Reviews struct {
	Pool *pgxpool.Pool
	Bus  *events.Bus
}

type Card struct {
	Target   Target
	Messages []string
	Reason   Reason
	Question agentquestion.Payload
}

const Revised Reason = "revised"

var ErrReview = errors.New("outbound review unavailable")

func digest(d Draft) []byte {
	// JSON distinguishes chunk boundaries and all destination fields. No normalization.
	b, _ := json.Marshal(d)
	sum := sha256.Sum256(b)
	return sum[:]
}

func SameReview(row db.ChannelTaskDelivery, d Draft) bool {
	return bytes.Equal(row.ReviewDigest, digest(d))
}

func eligible(ctx context.Context, q *db.Queries, m db.Member, t db.AgentTaskQueue) bool {
	if !capability.Can(m.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true}) {
		return false
	}
	projects, err := projectaccess.TaskProjects(ctx, q, t)
	if err != nil {
		return false
	}
	hidden, err := projectaccess.ForMember(ctx, q, m)
	return err == nil && hidden.CanSeeProjects(projects)
}

// Request saves only a digest on the frozen task route. The owner fetches
// the actual text through an authenticated preview, never a push notification.
func (r *Reviews) Request(ctx context.Context, t db.AgentTaskQueue, d Draft, reason Reason) error {
	switch reason {
	case Revised, IssueKey, InternalLink, InternalTerm, PrivateAddress, Secret, Meaning:
	default:
		return nil
	}
	if !validBatch(d.Messages) || d.HasMedia || d.PrivateOwner {
		return ErrReview
	}
	ws, err := util.ParseUUID(d.Target.Workspace)
	if err != nil {
		return err
	}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	id := dbid.NewV7()
	rows, err := q.HoldOutboundReview(ctx, db.HoldOutboundReviewParams{TaskID: t.ID, WorkspaceID: ws, ReviewID: id, Digest: digest(d), Reason: string(reason)})
	if err != nil || rows == 0 {
		return err
	}
	members, err := q.ListMembers(ctx, ws)
	if err != nil {
		return err
	}
	details, _ := json.Marshal(map[string]string{"outbound_review_id": util.UUIDToString(id), "task_id": util.UUIDToString(t.ID)})
	var notices inbox.Deferred
	notified := false
	for _, m := range members {
		if !eligible(ctx, q, m, t) {
			continue
		}
		_, inserted, err := inbox.Deliver(ctx, q, &notices, inbox.Notification{Params: db.CreateInboxItemParams{
			WorkspaceID: ws, RecipientType: string(publicapiv1.ActorMember), RecipientID: m.UserID, Type: "agent_question", Severity: "attention",
			Title: "Review a held outbound reply", ActorType: pgtype.Text{String: "system", Valid: true}, Details: details,
		}})
		if err != nil {
			return err
		}
		notified = notified || inserted
	}
	if !notified {
		return ErrReview
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	notices.Flush(r.Bus)
	return nil
}

// Decide accepts only server-reconstructed drafts. A nil delivery callback
// previews a card. A claim commits before sending, even if Discord times out.
func (r *Reviews) Decide(ctx context.Context, t db.AgentTaskQueue, row db.ChannelTaskDelivery, id pgtype.UUID, msg db.ChatMessage, d Draft, deliver func(CheckedDelivery) error) (Card, error) {
	p, ok := middleware.PrincipalFromContext(ctx)
	if !ok || !middleware.IsPrimaryLoginSession(ctx) || p.AgentID != "" || p.TaskID != "" || !id.Valid || row.ReviewID != id || row.ApprovedAt.Valid {
		return Card{}, ErrReview
	}
	actor, err := util.ParseUUID(p.UserID)
	if err != nil {
		return Card{}, ErrReview
	}
	ws, err := util.ParseUUID(d.Target.Workspace)
	if err != nil {
		return Card{}, ErrReview
	}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return Card{}, ErrReview
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	owners, err := q.LockWorkspaceOwners(ctx, ws)
	if err != nil {
		return Card{}, ErrReview
	}
	m, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{WorkspaceID: ws, UserID: actor})
	if err != nil || !slices.Contains(owners, m.ID) || !eligible(ctx, q, m, t) {
		return Card{}, ErrReview
	}
	d.Messages = slices.Clone(d.Messages)
	if t.ID != row.TaskID || msg.TaskID != t.ID || msg.ChatSessionID != t.ChatSessionID || strings.Join(d.Messages, "") != msg.Content || !validBatch(d.Messages) || d.HasMedia || d.PrivateOwner || !SameReview(row, d) {
		return Card{}, ErrReview
	}
	if deliver == nil {
		allowOther := false
		question := agentquestion.Question{ID: "outbound", Type: agentquestion.TypeSingle, Title: "Send this exact reply once?", AllowOther: &allowOther, Options: []agentquestion.Option{{ID: "hold", Label: "Keep held", Recommended: true}, {ID: "send", Label: "Send once"}}}
		return Card{Target: d.Target, Messages: d.Messages, Reason: Reason(row.ReviewReason.String), Question: agentquestion.Payload{Questions: []agentquestion.Question{question}}}, nil
	}
	n, err := q.ConsumeOutboundReview(ctx, db.ConsumeOutboundReviewParams{WorkspaceID: ws, TaskID: t.ID, ActorID: actor, ReviewID: id, Digest: digest(d), MessageID: msg.ID, Content: msg.Content})
	if err != nil || n != 1 || tx.Commit(ctx) != nil {
		return Card{}, ErrReview
	}
	return Card{}, deliver(CheckedDelivery{d})
}
