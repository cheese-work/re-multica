package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/integrations/channel/engine"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/outboundguard"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/internal/util/secretbox"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestDiscordInboundGateDB(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated test database")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Skipf("test database unavailable: %v", err)
	}

	fx := testutil.New(pool, "", "")
	tag := uuid.NewString()
	owner := fx.User(t, "Installer", tag+"-owner@example.test")
	member := fx.User(t, "Member", tag+"-member@example.test")
	former := fx.User(t, "Former member", tag+"-former@example.test")
	fx.WorkspaceID = fx.Workspace(t, "Discord inbound", "discord-"+tag)
	fx.UserID = owner
	fx.Member(t, fx.WorkspaceID, owner, "owner")
	fx.Member(t, fx.WorkspaceID, member, "member")
	runtimeID := fx.Runtime(t, "Discord test runtime")
	agentID := fx.Agent(t, "Discord test agent", runtimeID)
	const token = "synthetic.bot.token"
	botID := "bot-" + tag
	replies := make(chan string, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/@me":
			if r.Header.Get("Authorization") != "Bot "+token {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(DiscordUser{ID: botID, Username: "TestBot", Bot: true})
		case "/channels/direct/messages", "/channels/server/messages", "/channels/group/messages":
			var body struct {
				Content string `json:"content"`
				Flags   int    `json:"flags"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad fixture request", http.StatusBadRequest)
				return
			}
			if body.Flags != 1<<2 {
				t.Error("agent reply must suppress automatic embeds")
			}
			select {
			case replies <- body.Content:
			default:
				t.Error("duplicate Discord reply")
			}
			reply := "test-reply"
			if r.URL.Path != "/channels/direct/messages" {
				reply = "outside-reply"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": reply})
		case "/channels/direct":
			_, _ = io.WriteString(w, `{"type":1,"recipients":[{"id":"owner"}]}`)
		case "/channels/group":
			_, _ = io.WriteString(w, `{"type":3}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()

	q := db.New(pool)
	key := bytes.Repeat([]byte{42}, 32)
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	install, err := NewInstallService(q, pool, box, logger)
	if err != nil {
		t.Fatal(err)
	}
	install.apiBase = provider.URL
	row, err := install.Register(ctx, RegisterParams{
		WorkspaceID: util.MustParseUUID(fx.WorkspaceID),
		AgentID:     util.MustParseUUID(agentID),
		InitiatorID: util.MustParseUUID(owner),
		BotToken:    token,
	})
	if err != nil {
		t.Fatal(err)
	}
	fx.Cleanup(t, "DELETE FROM channel_installation WHERE id=$1", row.ID)
	fx.Cleanup(t, "DELETE FROM channel_inbound_audit WHERE installation_id=$1", row.ID)
	fx.Cleanup(t, "DELETE FROM channel_inbound_message_dedup WHERE installation_id=$1", row.ID)
	fx.Cleanup(t, "DELETE FROM agent_task_queue WHERE agent_id=$1", agentID)
	fx.Cleanup(t, testutil.DeleteIssuesWhere("workspace_id=$1"), fx.WorkspaceID)
	fx.Cleanup(t, testutil.DeleteChatSessionsWhere("workspace_id=$1"), fx.WorkspaceID)
	fx.Cleanup(t, "DELETE FROM channel_chat_session_binding WHERE installation_id=$1", row.ID)
	fx.Cleanup(t, "DELETE FROM channel_outbound_message WHERE installation_id=$1", row.ID)
	fx.Cleanup(t, "DELETE FROM channel_task_delivery WHERE installation_id=$1", row.ID)
	if bytes.Contains(row.Config, []byte(token)) {
		t.Fatal("registered installation stored the plaintext token")
	}
	if credentials, err := decodeCredentials(row.Config, box.Open); err != nil || credentials.BotToken != token {
		t.Fatal("registered installation did not store a decryptable token")
	}

	for _, binding := range []struct{ sender, user string }{
		{"owner", owner}, {"denied", member}, {"former", former},
	} {
		fx.Insert(t, "channel_user_binding", testutil.Cols{
			"workspace_id": fx.WorkspaceID, "multica_user_id": binding.user, "installation_id": row.ID,
			"channel_type": TypeDiscord, "channel_user_id": binding.sender,
		})
	}
	bus := events.New()
	tasks := service.NewTaskService(q, pool, realtime.NewHub(), bus)
	issues := service.NewIssueService(q, pool, bus, nil, tasks)
	router := engine.NewRouter(issues, tasks, q, engine.RouterConfig{Logger: logger})
	router.Register(TypeDiscord, NewDiscordResolverSet(q, pool, nil))
	c := discordChannel{api: newAPIClient(provider.URL, token, nil), botID: botID, handler: router.Handle}
	mentioned := []gatewayMention{{ID: botID}}
	tagged := "<@" + botID + "> "

	surfaces := []struct {
		name, channelID, guildID, content string
		mentions                          []gatewayMention
	}{
		{"DM", "direct", "", "hello", nil},
		{"server channel", "server", "guild", tagged + "hello", mentioned},
		{"group DM", "group", "", tagged + "hello", mentioned},
		{"/issue", "group", "", tagged + "/issue build check", mentioned},
	}
	for _, surface := range surfaces {
		t.Run(surface.name, func(t *testing.T) {
			for _, actor := range []struct {
				id     string
				reason engine.DropReason
			}{
				{"unknown", engine.DropReasonUnboundUser},
				{"former", engine.DropReasonNonWorkspaceMember},
				{"denied", engine.DropReasonInvokeDenied},
			} {
				id := uuid.NewString()
				if err := c.handleMessage(ctx, gatewayMessage{
					ID: id, ChannelID: surface.channelID, GuildID: surface.guildID, Content: surface.content,
					Mentions: surface.mentions, Author: gatewayAuthor{ID: actor.id},
				}); err != nil {
					t.Fatal(err)
				}
				var reason string
				fx.QueryRow(t, "SELECT drop_reason FROM channel_inbound_audit WHERE installation_id=$1 AND channel_event_id=$2", row.ID, id).Scan(&reason)
				if reason != string(actor.reason) {
					t.Errorf("sender %s: drop reason=%q, want %q", actor.id, reason, actor.reason)
				}
			}
		})
	}
	for _, channelID := range []string{"group", "missing"} {
		if err := c.handleMessage(ctx, gatewayMessage{
			ID: uuid.NewString(), ChannelID: channelID, Content: "unaddressed", Author: gatewayAuthor{ID: "owner"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []struct{ sql, id string }{
		{"SELECT count(*) FROM chat_session WHERE workspace_id=$1", fx.WorkspaceID},
		{"SELECT count(*) FROM issue WHERE workspace_id=$1", fx.WorkspaceID},
		{"SELECT count(*) FROM agent_task_queue WHERE agent_id=$1", agentID},
	} {
		if count := fx.Count(t, query.sql, query.id); count != 0 {
			t.Fatalf("denied input had side effects (%s): %d", query.sql, count)
		}
	}
	for _, surface := range surfaces {
		if err := c.handleMessage(ctx, gatewayMessage{
			ID: uuid.NewString(), ChannelID: surface.channelID, GuildID: surface.guildID, Content: surface.content,
			Mentions: surface.mentions, Author: gatewayAuthor{ID: "owner"},
		}); err != nil {
			t.Fatalf("%s: %v", surface.name, err)
		}
	}
	if got := fx.Count(t, "SELECT count(*) FROM chat_session WHERE workspace_id=$1", fx.WorkspaceID); got != 3 {
		t.Fatalf("accepted messages opened %d chats, want direct, server, and group chats", got)
	}
	if got := fx.Count(t, "SELECT count(*) FROM issue WHERE workspace_id=$1 AND origin_type='discord_chat'", fx.WorkspaceID); got != 1 {
		t.Fatalf("accepted /issue created %d Discord issues", got)
	}
	if got := fx.Count(t, "SELECT count(*) FROM agent_task_queue WHERE agent_id=$1", agentID); got < 3 {
		t.Fatalf("accepted messages queued %d runs, want at least one per chat", got)
	}

	outbound := NewOutbound(q, outboundguard.Gate{}, box.Open, provider.URL, logger)
	for _, outside := range []string{"server", "group"} {
		var taskID, chatID string
		fx.QueryRow(t, `SELECT task.id, task.chat_session_id FROM agent_task_queue task
			JOIN channel_task_delivery d ON d.task_id=task.id
			WHERE d.installation_id=$1 AND d.channel_chat_id=$2`, row.ID, outside).Scan(&taskID, &chatID)
		if err := outbound.processEvent(ctx, events.Event{
			ChatSessionID: chatID, TaskID: taskID, Payload: protocol.ChatDonePayload{Content: "held fixture reply"},
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-replies:
			t.Fatalf("outside audience received an unchecked reply (%s)", outside)
		default:
		}
	}

	var taskID, chatID string
	fx.QueryRow(t, `SELECT task.id, task.chat_session_id FROM agent_task_queue task
		JOIN channel_task_delivery d ON d.task_id=task.id
		WHERE d.installation_id=$1 AND d.channel_chat_id='direct'`, row.ID).Scan(&taskID, &chatID)
	replyID := fx.Insert(t, "chat_message", testutil.Cols{
		"chat_session_id": chatID, "task_id": taskID, "role": "assistant", "content": "fixture reply",
	})
	if err := outbound.processEvent(ctx, events.Event{
		ChatSessionID: chatID, TaskID: taskID, Payload: protocol.ChatDonePayload{Content: "fixture reply"},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case reply := <-replies:
		if reply != "fixture reply" {
			t.Fatalf("Discord received %q, want fixture reply", reply)
		}
	default:
		t.Fatal("Discord did not receive the completed reply")
	}
	if count := fx.Count(t, "SELECT count(*) FROM chat_message WHERE id=$1 AND channel_outbound_message_ids=ARRAY['test-reply']", replyID); count != 1 {
		t.Fatal("Discord reply provenance was not persisted")
	}

	// The real gate is still off. Exercise a separately configured gate without a model call.
	if os.Getenv("MULTICA_CAUSE_POLICY_JSON") == "" {
		policy, err := os.ReadFile("../../ciguard/testdata/cause.json")
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("MULTICA_CAUSE_POLICY_JSON", string(policy))
	}
	var adviceLog, reviewLog bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&adviceLog, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	outbound = NewOutbound(q, outboundguard.Gate{
		Terms: func(context.Context, string) ([]outboundguard.Term, error) {
			return []outboundguard.Term{{Kind: "issue_prefix", Value: "QA"}}, nil
		},
		Meaning: func(context.Context, string, []string) (bool, error) { return true, nil },
	}, box.Open, provider.URL, slog.New(slog.NewJSONHandler(&reviewLog, nil)))
	outbound.Reviews = &outboundguard.Reviews{Pool: pool, Bus: bus}
	fx.Cleanup(t, "DELETE FROM inbox_item WHERE workspace_id=$1", fx.WorkspaceID)
	fx.QueryRow(t, `SELECT d.task_id,t.chat_session_id FROM channel_task_delivery d JOIN agent_task_queue t ON t.id=d.task_id WHERE d.installation_id=$1 AND d.channel_chat_id='server'`, row.ID).Scan(&taskID, &chatID)
	const held = "Most likely cause is a failed retry. Do not share QA-123."
	msgID := fx.Insert(t, "chat_message", testutil.Cols{"chat_session_id": chatID, "task_id": taskID, "role": "assistant", "content": held})
	event := events.Event{ChatSessionID: chatID, TaskID: taskID, Payload: protocol.ChatDonePayload{Content: held}}
	for range 2 {
		if err := outbound.processEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	if len(replies) != 0 || fx.Count(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2 AND details ? 'outbound_review_id' AND details::text NOT LIKE '%QA-123%'", fx.WorkspaceID, owner) != 1 {
		t.Fatal("want exactly one private notification without message text")
	}
	taskKey := util.MustParseUUID(taskID)
	delivery, err := q.GetChannelTaskDelivery(ctx, taskKey)
	if err != nil || !delivery.ReviewID.Valid {
		t.Fatal("missing pending review")
	}
	login := func(id string) context.Context {
		return middleware.WithPrincipal(middleware.WithLoginSession(ctx), middleware.Principal{CredentialType: middleware.CredentialSessionCookie, UserID: id, Client: auth.SessionClientLogin})
	}
	ownerCtx := login(owner)
	review := func(c context.Context, send bool) error {
		_, err := outbound.Review(c, row.WorkspaceID, taskKey, delivery.ReviewID, send)
		return err
	}
	for _, denied := range []context.Context{ctx, login(member), middleware.WithPrincipal(middleware.WithLoginSession(ctx), middleware.Principal{CredentialType: middleware.CredentialTaskToken, UserID: owner, AgentID: agentID})} {
		if review(denied, false) == nil || review(denied, true) == nil {
			t.Fatal("unauthorized review")
		}
	}
	card, err := outbound.Review(ownerCtx, row.WorkspaceID, taskKey, delivery.ReviewID, false)
	if err != nil || card.Messages[0] != held || card.Target.Conversation != "server" || card.Reason != outboundguard.IssueKey {
		t.Fatalf("invalid preview: %v", err)
	}
	update := func(sql string, args ...any) {
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	update("UPDATE chat_message SET content=$1 WHERE id=$2", held+" ", msgID)
	if review(ownerCtx, true) == nil {
		t.Fatal("approved edited text")
	}
	update("UPDATE chat_message SET content=$1 WHERE id=$2", held, msgID)
	update("UPDATE channel_task_delivery SET channel_chat_id='group' WHERE task_id=$1", taskID)
	if review(ownerCtx, true) == nil {
		t.Fatal("approved changed destination")
	}
	update("UPDATE channel_task_delivery SET channel_chat_id='server' WHERE task_id=$1", taskID)
	reviewWithoutGate := NewOutbound(q, outboundguard.Gate{}, box.Open, provider.URL, logger)
	reviewWithoutGate.Reviews = outbound.Reviews
	if _, err := reviewWithoutGate.Review(ownerCtx, row.WorkspaceID, taskKey, delivery.ReviewID, true); err == nil {
		t.Fatal("approved with inactive gate")
	}
	if len(replies) != 0 {
		t.Fatal("posted before valid approval")
	}
	const advisory = `"guard":"cause_evidence"`
	if bytes.Contains(adviceLog.Bytes(), []byte(advisory)) {
		t.Fatal("warned before valid approval")
	}
	var wg sync.WaitGroup
	results := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			request, cancel := context.WithCancel(ownerCtx)
			defer cancel()
			// Closing the tab during credential decoding happens after the claim commits.
			sender := *outbound
			sender.decrypt = func(ciphertext []byte) ([]byte, error) {
				cancel()
				return box.Open(ciphertext)
			}
			_, err := sender.Review(request, row.WorkspaceID, taskKey, delivery.ReviewID, true)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	n := 0
	for err := range results {
		if err == nil {
			n++
		}
	}
	if n != 1 || len(replies) != 1 || <-replies != held || review(ownerCtx, true) == nil {
		t.Fatalf("expected one approved post, got %d successes", n)
	}
	if bytes.Contains(reviewLog.Bytes(), []byte(held)) || !bytes.Contains(reviewLog.Bytes(), []byte("outbound approved")) {
		t.Fatal("missing safe approval event")
	}
	if got := bytes.Count(adviceLog.Bytes(), []byte(advisory)); got != 1 {
		t.Fatalf("got %d cause advisories, want one", got)
	}
	for _, fragment := range []string{"failed retry", "QA-123"} {
		if bytes.Contains(adviceLog.Bytes(), []byte(fragment)) || bytes.Contains(reviewLog.Bytes(), []byte(fragment)) {
			t.Fatal("logged held draft text")
		}
	}
}

func TestOutboundReviewMigration(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a test database")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	// Shadow only the affected table so concurrent tests never see our DDL.
	if _, err := tx.Exec(ctx, "CREATE TEMP TABLE channel_task_delivery(task_id uuid); INSERT INTO channel_task_delivery VALUES (gen_random_uuid())"); err != nil {
		t.Fatal(err)
	}
	for _, direction := range []string{"up", "down", "up"} {
		sql, err := os.ReadFile("../../../migrations/990125_outbound_review." + direction + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM channel_task_delivery WHERE review_id IS NULL AND approved_at IS NULL").Scan(&n); err != nil || n != 1 {
		t.Fatalf("legacy delivery count %d, error %v", n, err)
	}
}
