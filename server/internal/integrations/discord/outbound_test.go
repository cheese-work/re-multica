package discord

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/integrations/channel"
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
	var log strings.Builder
	outbound := NewOutbound(dbFixture, guard, func([]byte) ([]byte, error) {
		return []byte("test-bot-token"), nil
	}, provider.URL, slog.New(slog.NewTextHandler(&log, nil)))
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
	if !strings.Contains(log.String(), "outbound held") || !strings.Contains(log.String(), "outbound sent") || strings.Count(log.String(), "channel=discord") != 2 || strings.Contains(log.String(), "QA-123") || strings.Contains(log.String(), "Release available") {
		t.Fatal("expected content-free held and sent events for Discord")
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

func TestDiscordRejectsUncheckedSend(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("unchecked send reached Discord")
		_, _ = io.WriteString(w, `{"id":"posted"}`)
	}))
	defer provider.Close()
	c := discordChannel{api: newAPIClient(provider.URL, "test-bot-token", nil)}
	if _, err := c.Send(t.Context(), channel.OutboundMessage{ChatID: "room", Text: "unchecked"}); err == nil {
		t.Fatal("expected a rejected send")
	}
}

type ownerFixture struct {
	outboundQueries
	binding db.ChannelUserBinding
	role    string
}

func (f ownerFixture) GetChannelUserBindingByUserID(_ context.Context, p db.GetChannelUserBindingByUserIDParams) (db.ChannelUserBinding, error) {
	if p.ChannelUserID != f.binding.ChannelUserID || p.InstallationID != f.binding.InstallationID {
		return db.ChannelUserBinding{}, io.EOF
	}
	return f.binding, nil
}

func (f ownerFixture) GetMemberByUserAndWorkspace(context.Context, db.GetMemberByUserAndWorkspaceParams) (db.Member, error) {
	return db.Member{Role: f.role}, nil
}

func TestPrivateOwnerRequiresCurrentRecipientAndRole(t *testing.T) {
	id := func() pgtype.UUID { return util.MustParseUUID(uuid.NewString()) }
	inst := db.ChannelInstallation{ID: id(), WorkspaceID: id()}
	owner := id()
	const dm = `{"type":1,"recipients":[{"id":"linked"}]}`
	for _, tc := range []struct {
		name, response, role, sender string
		originator                   pgtype.UUID
		want                         bool
	}{
		{"verified", dm, "owner", "linked", owner, true},
		{"no sender snapshot", dm, "owner", "", owner, true},
		{"conflicting snapshot", dm, "owner", "different", owner, false},
		{"new originator", dm, "owner", "", id(), false},
		{"former owner", dm, "admin", "", owner, false},
		{"unknown", `{}`, "owner", "", owner, false},
		{"different DM", `{"type":1,"recipients":[{"id":"other"}]}`, "owner", "", owner, false},
		{"group", `{"type":3,"recipients":[{"id":"linked"}]}`, "owner", "", owner, false},
		{"extra recipient", `{"type":1,"recipients":[{"id":"linked"},{"id":"other"}]}`, "owner", "", owner, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/channels/direct" {
					t.Error("unexpected recipient lookup")
				}
				_, _ = io.WriteString(w, tc.response)
			}))
			defer provider.Close()
			q := ownerFixture{binding: db.ChannelUserBinding{ChannelUserID: "linked", InstallationID: inst.ID, WorkspaceID: inst.WorkspaceID, MulticaUserID: owner}, role: tc.role}
			d := db.ChannelTaskDelivery{ChatType: string(channel.ChatTypeP2P), ChannelChatID: "direct", ChannelSenderID: pgtype.Text{String: tc.sender, Valid: tc.sender != ""}}
			o := Outbound{q: q}
			if got := o.privateOwner(t.Context(), newAPIClient(provider.URL, "bot", nil), inst, d, tc.originator, "direct"); got != tc.want {
				t.Fatalf("private owner = %v, want %v", got, tc.want)
			}
		})
	}
}
