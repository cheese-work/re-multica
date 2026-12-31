package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/integrations/channel"
	"github.com/multica-ai/multica/server/internal/integrations/channel/engine"
	"github.com/multica-ai/multica/server/internal/outboundguard"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// outboundQueries is the slice of generated queries the Discord outbound
// subscriber needs. *db.Queries satisfies it.
type outboundQueries interface {
	GetChannelUserBindingByUserID(context.Context, db.GetChannelUserBindingByUserIDParams) (db.ChannelUserBinding, error)
	GetMemberByUserAndWorkspace(context.Context, db.GetMemberByUserAndWorkspaceParams) (db.Member, error)
	GetAgentTask(ctx context.Context, id pgtype.UUID) (db.AgentTaskQueue, error)
	TaskHasChannelIngestedMessages(ctx context.Context, taskID pgtype.UUID) (bool, error)
	GetChannelTaskDelivery(ctx context.Context, taskID pgtype.UUID) (db.ChannelTaskDelivery, error)
	GetChannelInstallation(ctx context.Context, arg db.GetChannelInstallationParams) (db.ChannelInstallation, error)
	SetChatMessageChannelOutboundProvenanceByTask(ctx context.Context, arg db.SetChatMessageChannelOutboundProvenanceByTaskParams) (int64, error)
	RecordChannelOutboundMessage(ctx context.Context, arg db.RecordChannelOutboundMessageParams) error
}

// Outbound delivers an agent's chat reply back to Discord — the outbound half
// of the round trip. It mirrors slack.Outbound: on EventChatDone it finds the
// Discord chat binding for the finished task's session and posts the reply into
// the originating channel. Sessions with no Discord binding are ignored, so it
// coexists with the other channel subscribers on the shared event bus.
//
// ponytail: no streaming/placeholder edits. Discord has no message-edit stream
// protocol, and one send on completion is the whole UX the other BYO adapters
// need. Add throttled edits if a live "typing answer" is requested.
type Outbound struct {
	Reviews *outboundguard.Reviews
	guard   outboundguard.Gate
	q       outboundQueries
	decrypt Decrypter
	logger  *slog.Logger
	apiBase string
}

// NewOutbound builds the Discord outbound subscriber.
func NewOutbound(q outboundQueries, guard outboundguard.Gate, decrypt Decrypter, apiBase string, logger *slog.Logger) *Outbound {
	if logger == nil {
		logger = slog.Default()
	}
	return &Outbound{q: q, guard: guard, decrypt: decrypt, logger: logger, apiBase: apiBase}
}

// Register subscribes to the chat-done event on the bus.
func (o *Outbound) Register(bus *events.Bus) {
	bus.Subscribe(protocol.EventChatDone, o.handleEvent)
}

func (o *Outbound) handleEvent(e events.Event) {
	// Bus delivery is synchronous, so a stuck Discord HTTP call must not wedge
	// the publish call site: use a fresh ctx with a tight timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := o.processEvent(ctx, e); err != nil {
		o.logger.WarnContext(ctx, "discord outbound: reply delivery failed",
			"error", err, "chat_session_id", e.ChatSessionID)
	}
}

func (o *Outbound) processEvent(ctx context.Context, e events.Event) error {
	sessionID, err := util.ParseUUID(e.ChatSessionID)
	if err != nil || !sessionID.Valid {
		// Issue / autopilot tasks carry no chat_session.
		return nil
	}
	content := chatDoneContent(e.Payload)
	if content == "" {
		return nil // nothing to say (empty completion)
	}
	taskID, ok := chatDoneTaskID(e)
	if !ok {
		return nil
	}
	delivery, err := o.q.GetChannelTaskDelivery(ctx, taskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // direct Chat or another channel
		}
		return fmt.Errorf("lookup discord task delivery: %w", err)
	}
	if delivery.ChannelType != string(TypeDiscord) {
		return nil
	}
	task, err := o.q.GetAgentTask(ctx, taskID)
	if err != nil {
		return fmt.Errorf("load agent task: %w", err)
	}
	if task.ChatSessionID != sessionID {
		return nil
	}
	// A web/mobile chat task can reuse a session that originated in Discord;
	// its reply belongs only in Multica. Fail closed when the origin cannot be
	// established.
	deliver, err := engine.TaskInputIsChannelIngested(ctx, o.q, task)
	if err != nil {
		return fmt.Errorf("classify task input origin: %w", err)
	}
	if !deliver {
		return nil
	}
	inst, err := o.q.GetChannelInstallation(ctx, db.GetChannelInstallationParams{
		ID:          delivery.InstallationID,
		ChannelType: string(TypeDiscord),
	})
	if err != nil {
		return fmt.Errorf("load discord installation: %w", err)
	}
	if inst.Status != "active" {
		return nil // revoked between trigger and reply
	}
	creds, err := decodeCredentials(inst.Config, o.decrypt)
	if err != nil {
		return fmt.Errorf("decode discord credentials: %w", err)
	}
	chatID := outboundChatID(delivery)
	api := newAPIClient(o.apiBase, creds.BotToken, nil)
	if delivery.ApprovedAt.Valid {
		return nil
	}
	draft := replyDraft(inst, delivery, content)
	draft.PrivateOwner = o.privateOwner(ctx, api, inst, delivery, task.OriginatorUserID, chatID)
	// Replaying a completion cannot clear a pending decision.
	if delivery.ReviewID.Valid {
		if o.Reviews == nil || o.guard.Terms == nil || o.guard.Meaning == nil || outboundguard.SameReview(delivery, draft) {
			return nil
		}
		o.logger.InfoContext(ctx, "outbound held", "channel", draft.Target.Channel, "task_id", taskID, "reason", "revised")
		return o.Reviews.Request(ctx, task, draft, outboundguard.Revised)
	}
	reason, err := o.guard.Dispatch(ctx, draft, func(ctx context.Context, checked outboundguard.CheckedDelivery) error {
		return o.post(ctx, api, delivery, checked)
	})
	if reason != "" {
		o.logger.InfoContext(ctx, "outbound held", "channel", draft.Target.Channel, "task_id", taskID, "reason", reason)
		if o.Reviews != nil && o.guard.Terms != nil && o.guard.Meaning != nil {
			return o.Reviews.Request(ctx, task, draft, reason)
		}
	}
	return err
}

func replyDraft(inst db.ChannelInstallation, delivery db.ChannelTaskDelivery, content string) outboundguard.Draft {
	return outboundguard.Draft{
		Target: outboundguard.Target{
			Workspace: util.UUIDToString(inst.WorkspaceID), Channel: string(TypeDiscord),
			Installation: util.UUIDToString(inst.ID), Conversation: outboundChatID(delivery),
			ReplyTo: delivery.ChannelMessageID.String, Thread: delivery.ChannelThreadID.String,
		},
		Messages: chunkMessage(content, maxMessageRunes),
	}
}

func (o *Outbound) post(ctx context.Context, api *apiClient, delivery db.ChannelTaskDelivery, checked outboundguard.CheckedDelivery) error {
	taskID := delivery.TaskID
	var messageIDs []string
	target := checked.Target()
	replyTo := target.ReplyTo
	for _, chunk := range checked.Messages() {
		id, err := api.sendMessage(ctx, target.Conversation, chunk, replyTo, true)
		if err != nil {
			return err
		}
		messageIDs = append(messageIDs, id)
		replyTo = ""
	}
	chatID := target.Conversation
	o.logger.InfoContext(ctx, "outbound sent", "channel", target.Channel, "task_id", taskID)
	rows, err := o.q.SetChatMessageChannelOutboundProvenanceByTask(ctx, db.SetChatMessageChannelOutboundProvenanceByTaskParams{
		ChannelType:    pgtype.Text{String: string(TypeDiscord), Valid: true},
		InstallationID: delivery.InstallationID,
		ChannelChatID:  pgtype.Text{String: chatID, Valid: true},
		MessageIds:     messageIDs,
		TaskID:         taskID,
	})
	if err != nil {
		return fmt.Errorf("record discord reply provenance: %w", err)
	}
	if rows != 1 {
		return fmt.Errorf("record discord reply provenance: updated %d assistant rows, want 1", rows)
	}
	for _, messageID := range messageIDs {
		if err := o.q.RecordChannelOutboundMessage(ctx, db.RecordChannelOutboundMessageParams{
			OutboundInstallationID: delivery.InstallationID,
			OutboundChannelType:    delivery.ChannelType,
			OutboundMessageID:      messageID,
			OutboundBindingID:      delivery.BindingID,
			OutboundRouteRevision:  delivery.RouteRevision,
			OutboundTaskID:         taskID,
			OutboundKind:           "task_reply",
		}); err != nil {
			return fmt.Errorf("record discord outbound message: %w", err)
		}
	}
	return nil
}

// A private-owner exception requires the linked originator to still own the
// workspace and the actual send destination to be a Discord DM.
func (o *Outbound) privateOwner(ctx context.Context, api *apiClient, inst db.ChannelInstallation, delivery db.ChannelTaskDelivery, originator pgtype.UUID, chatID string) bool {
	if delivery.ChatType != string(channel.ChatTypeP2P) || chatID != delivery.ChannelChatID || !originator.Valid {
		return false
	}
	// DM generations may omit the trigger sender. Always verify the current
	// recipient against the initiating user, even when a sender was recorded.
	info, err := api.getChannel(ctx, chatID)
	if err != nil || info.Type != discordDM || len(info.Recipients) != 1 {
		return false
	}
	recipient := info.Recipients[0].ID
	if recipient == "" || (delivery.ChannelSenderID.Valid && delivery.ChannelSenderID.String != recipient) {
		return false
	}
	binding, err := o.q.GetChannelUserBindingByUserID(ctx, db.GetChannelUserBindingByUserIDParams{
		InstallationID: inst.ID, ChannelUserID: recipient,
	})
	if err != nil || binding.WorkspaceID != inst.WorkspaceID || binding.MulticaUserID != originator {
		return false
	}
	member, err := o.q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		WorkspaceID: inst.WorkspaceID, UserID: originator,
	})
	return err == nil && capability.Can(member.Role, capability.WorkspaceConfigApprove, capability.Resource{Visible: true, Listed: true})
}

// outboundChatID recovers the real send target from the chat binding. The
// channel_chat_id is the Discord channel id here, but the binding config is the
// documented routing slot, so prefer it when present.
func outboundChatID(delivery db.ChannelTaskDelivery) string {
	if len(delivery.Config) > 0 {
		var cfg discordBindingConfig
		if err := json.Unmarshal(delivery.Config, &cfg); err == nil && cfg.ChannelID != "" {
			return cfg.ChannelID
		}
	}
	return delivery.ChannelChatID
}

// chatDoneTaskID extracts the task id from the event envelope or the typed/map
// payload emitted by TaskService.
func chatDoneTaskID(e events.Event) (pgtype.UUID, bool) {
	raw := e.TaskID
	if raw == "" {
		switch p := e.Payload.(type) {
		case protocol.ChatDonePayload:
			raw = p.TaskID
		case map[string]any:
			raw, _ = p["task_id"].(string)
		}
	}
	id, err := util.ParseUUID(raw)
	return id, err == nil && id.Valid
}

// chatDoneContent extracts the reply text from an EventChatDone payload.
func chatDoneContent(payload any) string {
	switch p := payload.(type) {
	case protocol.ChatDonePayload:
		return p.Content
	case map[string]any:
		if s, ok := p["content"].(string); ok {
			return s
		}
	}
	return ""
}

// Review reconstructs the exact destination and reply from the server.
func (o *Outbound) Review(ctx context.Context, ws, taskID, id pgtype.UUID, send bool) (outboundguard.Card, error) {
	var empty outboundguard.Card
	if o == nil || o.Reviews == nil || o.guard.Terms == nil || o.guard.Meaning == nil {
		return empty, outboundguard.ErrReview
	}
	q := db.New(o.Reviews.Pool)
	row, err := q.GetChannelTaskDelivery(ctx, taskID)
	if err != nil || row.ChannelType != string(TypeDiscord) || row.ReviewID != id {
		return empty, outboundguard.ErrReview
	}
	inst, err := q.GetChannelInstallationInWorkspace(ctx, db.GetChannelInstallationInWorkspaceParams{ID: row.InstallationID, WorkspaceID: ws, ChannelType: row.ChannelType})
	if err != nil || inst.Status != "active" {
		return empty, outboundguard.ErrReview
	}
	task, err := q.GetAgentTask(ctx, taskID)
	if err != nil {
		return empty, outboundguard.ErrReview
	}
	msg, err := q.GetChatMessageByTaskAssistant(ctx, taskID)
	if err != nil || len(msg.ChannelOutboundMessageIds) > 0 {
		return empty, outboundguard.ErrReview
	}
	draft := replyDraft(inst, row, msg.Content)
	var post func(outboundguard.CheckedDelivery) error
	if send {
		post = func(checked outboundguard.CheckedDelivery) error {
			o.logger.InfoContext(ctx, "outbound approved", "channel", row.ChannelType, "task_id", taskID)
			creds, err := decodeCredentials(inst.Config, o.decrypt)
			if err != nil {
				return err
			}
			// The claim has committed. A disconnect must not interrupt delivery.
			sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			return o.post(sendCtx, newAPIClient(o.apiBase, creds.BotToken, nil), row, checked)
		}
	}
	return o.Reviews.Decide(ctx, task, row, id, msg, draft, post)
}
