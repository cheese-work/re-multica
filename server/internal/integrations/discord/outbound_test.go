package discord

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/outboundguard"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestOutboundChecksBeforeDiscordPost(t *testing.T) {
	workspace := util.MustParseUUID(uuid.NewString())
	installation := util.MustParseUUID(uuid.NewString())
	taskID := util.MustParseUUID(uuid.NewString())
	sessionID := util.MustParseUUID(uuid.NewString())
	dbFixture := outboundFixture{
		task: db.AgentTaskQueue{ID: taskID, ChatSessionID: sessionID},
		delivery: db.ChannelTaskDelivery{
			TaskID: taskID, InstallationID: installation, ChannelType: string(TypeDiscord), ChannelChatID: "room",
			ChannelMessageID: pgtype.Text{String: "trigger", Valid: true}, ChatType: "group",
		},
		installation: db.ChannelInstallation{
			ID: installation, WorkspaceID: workspace, Status: "active",
			Config: []byte(`{"bot_token_encrypted":"Y2lwaGVy"}`),
		},
	}
	type postedMessage struct {
		Content string `json:"content"`
		Flags   int    `json:"flags"`
		Reply   struct {
			MessageID string `json:"message_id"`
		} `json:"message_reference"`
	}
	posts := make(chan postedMessage, 4)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body postedMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
			r.Method != http.MethodPost || r.URL.Path != "/channels/room/messages" || body.Flags != 1<<2 {
			t.Error("unexpected Discord request")
		}
		select {
		case posts <- body:
		default:
			t.Error("unexpected additional Discord request")
		}
		_, _ = io.WriteString(w, `{"id":"posted"}`)
	}))
	defer provider.Close()
	guard := outboundguard.Gate{
		Terms: func(context.Context, string) ([]outboundguard.Term, error) {
			return []outboundguard.Term{{Kind: "issue_prefix", Value: "QA"}}, nil
		},
		Meaning: func(context.Context, string, []string) (bool, error) { return true, nil },
	}
	outbound := NewOutbound(dbFixture, guard, func([]byte) ([]byte, error) {
		return []byte("test-bot-token"), nil
	}, provider.URL, nil)
	event := events.Event{ChatSessionID: util.UUIDToString(sessionID), TaskID: util.UUIDToString(taskID)}
	padding := strings.Repeat("a", maxMessageRunes-3)
	event.Payload = protocol.ChatDonePayload{Content: padding + " QA-123"}
	if err := outbound.processEvent(t.Context(), event); err != nil || len(posts) != 0 {
		t.Fatalf("held split reply reached Discord: requests=%d, err=%v", len(posts), err)
	}
	clean := strings.Repeat("á", maxMessageRunes) + "Release available."
	event.Payload = protocol.ChatDonePayload{Content: clean}
	if err := outbound.processEvent(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if len(posts) != 2 {
		t.Fatalf("Discord received %d chunks, want two", len(posts))
	}
	first, second := <-posts, <-posts
	if first.Content+second.Content != clean || first.Reply.MessageID != "trigger" || second.Reply.MessageID != "" {
		t.Fatal("Discord changed checked text or the reply reference")
	}
}

type outboundFixture struct {
	outboundQueries
	task         db.AgentTaskQueue
	delivery     db.ChannelTaskDelivery
	installation db.ChannelInstallation
}

func (f outboundFixture) GetAgentTask(context.Context, pgtype.UUID) (db.AgentTaskQueue, error) {
	return f.task, nil
}

func (f outboundFixture) TaskHasChannelIngestedMessages(context.Context, pgtype.UUID) (bool, error) {
	return true, nil
}

func (f outboundFixture) GetChannelTaskDelivery(context.Context, pgtype.UUID) (db.ChannelTaskDelivery, error) {
	return f.delivery, nil
}

func (f outboundFixture) GetChannelInstallation(context.Context, db.GetChannelInstallationParams) (db.ChannelInstallation, error) {
	return f.installation, nil
}

func (f outboundFixture) SetChatMessageChannelOutboundProvenanceByTask(context.Context, db.SetChatMessageChannelOutboundProvenanceByTaskParams) (int64, error) {
	return 1, nil
}

func (f outboundFixture) RecordChannelOutboundMessage(context.Context, db.RecordChannelOutboundMessageParams) error {
	return nil
}
