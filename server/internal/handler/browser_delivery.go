package handler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/connectedapps"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// Subscribe on the publishing replica only, independently of realtime fanout. Never
// block domain writes on a slow provider. Inbox/unread state remains durable.
func (h *Handler) StartBrowserPush(ctx context.Context, bus *events.Bus) {
	h.browserPush = loadBrowserPush()
	if h.browserPush == nil {
		return
	}
	jobs := make(chan browserAlert, 256)
	enqueue := func(e events.Event) {
		a, ok := browserAlertFor(e)
		if !ok {
			return
		}
		select {
		case jobs <- a:
		default:
			slog.Warn("browser push capacity reached")
		}
	}
	bus.Subscribe(protocol.EventInboxNew, enqueue)
	for range 8 {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case a := <-jobs:
					work, cancel := context.WithTimeout(ctx, 15*time.Second)
					h.deliverBrowserAlert(work, a)
					cancel()
				}
			}
		}()
	}
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := h.Queries.DeleteExpiredBrowserPush(ctx); err != nil {
					slog.Warn("browser push cleanup failed")
				}
				if err := h.Queries.DeleteExpiredBrowserPushReceipts(ctx); err != nil {
					slog.Warn("browser push receipt cleanup failed")
				}
			}
		}
	}()
}

type browserAlert struct {
	workspace, user, id string
}

// Push is limited to newly created question and approval Inbox rows.
func browserAlertFor(e events.Event) (browserAlert, bool) {
	if e.Type != protocol.EventInboxNew {
		return browserAlert{}, false
	}
	p, _ := e.Payload.(map[string]any)
	i, _ := p["item"].(map[string]any)
	recipientType, _ := i["recipient_type"].(string)
	if recipientType != "member" {
		return browserAlert{}, false
	}
	kind, _ := i["type"].(string)
	if browserCardAnchor(kind) == "" {
		return browserAlert{}, false
	}
	user, _ := i["recipient_id"].(string)
	id, _ := i["id"].(string)
	a := browserAlert{workspace: e.WorkspaceID, user: user, id: id}
	return a, a.workspace != "" && a.user != "" && a.id != ""
}

func browserCardAnchor(kind string) string {
	switch kind {
	case agentQuestionInboxType:
		return "#comment-"
	case connectedapps.NotifActionRequested, connectedapps.NotifConnectRequested:
		return "#app-request-"
	default:
		return ""
	}
}

type pushMessage struct {
	Tag  string `json:"tag"`
	Path string `json:"path"`
}

func (h *Handler) deliverBrowserAlert(ctx context.Context, a browserAlert) {
	ws, err := util.ParseUUID(a.workspace)
	if err != nil {
		return
	}
	uid, err := util.ParseUUID(a.user)
	if err != nil {
		return
	}
	id, err := util.ParseUUID(a.id)
	if err != nil {
		return
	}
	item, err := h.Queries.GetInboxItemInWorkspace(ctx, db.GetInboxItemInWorkspaceParams{WorkspaceID: ws, ID: id})
	if err != nil || item.RecipientID != uid || item.RecipientType != "member" || item.Read || item.Archived || inbox.IsSnoozed(item, time.Now()) {
		return
	}
	devices, err := h.Queries.ListBrowserPush(ctx, db.ListBrowserPushParams{WorkspaceID: ws, UserID: uid, ApplicationKey: h.browserPush.public})
	if err != nil {
		slog.Warn("browser delivery lookup failed")
		return
	}
	if len(devices) == 0 || auth.IsTemporarilyDisabledUser(a.user, devices[0].Email) || auth.CheckUserAccess(ctx, a.user, devices[0].Email) != nil {
		return
	}
	if !capability.Can(devices[0].Membership, capability.WorkspaceRead, capability.Resource{Visible: true, Listed: true}) {
		return
	}
	msg, card, ok := h.browserCardMessage(ctx, item, devices[0].Slug)
	if !ok {
		return
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	// A slow endpoint must not use up the delivery window for other devices.
	var sends sync.WaitGroup
	for _, d := range devices {
		sends.Go(func() {
			if !pushEndpointAllowed(d.Endpoint) {
				return
			}
			// Claim before calling the provider. An ambiguous transport failure
			// must not turn a replayed event into a second notification.
			claimed, err := h.Queries.ClaimBrowserPushReceipt(ctx, db.ClaimBrowserPushReceiptParams{CardID: card, Endpoint: d.Endpoint})
			if err != nil {
				slog.Warn("browser push receipt claim failed")
			}
			if err == nil && claimed == 1 {
				h.sendBrowserPush(ctx, d, data)
			}
		})
	}
	sends.Wait()
}

// Keep retries within the lifetime of a new alert. Receipts are kept longer
// than this window, so even a replay on another replica cannot resend a card.
const browserCardMaxAge = 5 * time.Minute

func (h *Handler) browserCardMessage(ctx context.Context, item db.InboxItem, slug string) (pushMessage, pgtype.UUID, bool) {
	var msg pushMessage
	var card pgtype.UUID
	anchor := browserCardAnchor(item.Type)
	if anchor == "" {
		return msg, card, false
	}
	var details struct {
		CommentID string `json:"comment_id"`
		RequestID string `json:"request_id"`
	}
	if json.Unmarshal(item.Details, &details) != nil {
		return msg, card, false
	}
	ws := item.WorkspaceID
	recent := time.Now().Add(-browserCardMaxAge)
	if item.Type == agentQuestionInboxType {
		card, _ = util.ParseUUID(details.CommentID)
		q, err := h.Queries.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{WorkspaceID: ws, ID: card})
		if err != nil || q.IssueID != item.IssueID || len(q.Question) == 0 || q.DeletedAt.Valid || q.QuestionAnsweredAt.Valid || q.CreatedAt.Time.Before(recent) {
			return msg, card, false
		}
	} else {
		card, _ = util.ParseUUID(details.RequestID)
		r, err := h.Queries.GetAppActionRequest(ctx, db.GetAppActionRequestParams{WorkspaceID: ws, ID: card})
		if err != nil || r.IssueID != item.IssueID || r.Status != "pending" || !r.ExpiresAt.Time.After(time.Now()) || r.CreatedAt.Time.Before(recent) {
			return msg, card, false
		}
	}

	member, err := h.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{WorkspaceID: ws, UserID: item.RecipientID})
	if err != nil {
		return msg, card, false
	}
	hidden, err := projectaccess.ForMember(ctx, h.Queries, member)
	if err != nil {
		return msg, card, false
	}
	msg.Tag = uuidToString(card)
	root := "/" + url.PathEscape(slug)
	if !item.IssueID.Valid {
		msg.Path = root + "/inbox?issue=" + uuidToString(item.ID)
		return msg, card, hidden.CanSeeProject(pgtype.UUID{})
	}
	issue, err := h.Queries.GetIssueInWorkspaceWithoutDescription(ctx, db.GetIssueInWorkspaceWithoutDescriptionParams{WorkspaceID: ws, ID: item.IssueID})
	if err != nil || !hidden.CanSeeProject(issue.ProjectID) {
		return msg, card, false
	}
	ref := uuidToString(issue.ID)
	if prefix := h.getIssuePrefix(ctx, ws); prefix != "" {
		ref = service.IssueIdentifier(prefix, issue.Number)
	}
	msg.Path = root + "/issues/" + url.PathEscape(ref) + anchor + msg.Tag
	return msg, card, true
}

func (h *Handler) sendBrowserPush(ctx context.Context, d db.ListBrowserPushRow, data []byte) {
	cfg := h.browserPush
	send, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	sub := webpush.Subscription{Endpoint: d.Endpoint, Keys: webpush.Keys{Auth: d.AuthSecret, P256dh: d.P256dh}}
	// webpush-go appends padding to the payload. Limit capacity so concurrent
	// sends allocate their own padding instead of writing to the shared buffer.
	res, err := webpush.SendNotificationWithContext(send, data[:len(data):len(data)], &sub, &webpush.Options{
		HTTPClient: cfg.client, Subscriber: cfg.contact,
		VAPIDPublicKey: cfg.public, VAPIDPrivateKey: cfg.private,
		TTL: 300, Urgency: webpush.UrgencyHigh,
	})
	if err != nil {
		slog.Warn("browser push failed")
		return
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone {
		if err := h.Queries.DeleteBrowserPush(ctx, db.DeleteBrowserPushParams{UserID: d.UserID, LoginID: d.LoginID, Endpoint: d.Endpoint}); err != nil {
			slog.Warn("browser subscription removal failed")
		}
	} else if res.StatusCode >= 300 {
		slog.Warn("browser push rejected", "status", res.StatusCode)
	}
}
