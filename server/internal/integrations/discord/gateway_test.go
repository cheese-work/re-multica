package discord

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// TestGatewayIdentifyHeartbeatAndDispatch drives one Gateway session end to
// end: HELLO → IDENTIFY → a MESSAGE_CREATE dispatch reaches onMessage, and a
// server-requested reconnect ends run with an error so the Supervisor redials.
func TestGatewayIdentifyHeartbeatAndDispatch(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	var identified bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		_ = conn.WriteJSON(map[string]any{"op": opHello, "d": map[string]any{"heartbeat_interval": 50}})

		var identify gatewayPayload
		if err := conn.ReadJSON(&identify); err != nil {
			t.Errorf("read identify: %v", err)
			return
		}
		if identify.Op != opIdentify {
			t.Errorf("op = %d, want identify", identify.Op)
			return
		}
		var d struct {
			Token   string `json:"token"`
			Intents int    `json:"intents"`
		}
		if err := json.Unmarshal(identify.D, &d); err != nil {
			t.Errorf("identify payload: %v", err)
			return
		}
		if d.Token != "tok" || d.Intents&intentMessageContent == 0 {
			t.Errorf("identify = %+v", d)
		}
		identified = true

		_ = conn.WriteJSON(map[string]any{"op": opDispatch, "s": 1, "t": "MESSAGE_CREATE", "d": map[string]any{
			"id": "m1", "channel_id": "ch-1", "content": "hi", "author": map[string]any{"id": "u1"},
		}})
		// One heartbeat must arrive, then the server asks for a reconnect.
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		var hb gatewayPayload
		if err := conn.ReadJSON(&hb); err != nil {
			t.Errorf("read heartbeat: %v", err)
			return
		}
		if hb.Op != opHeartbeat {
			t.Errorf("op = %d, want heartbeat", hb.Op)
		}
		_ = conn.WriteJSON(map[string]any{"op": opHeartbeatAck})
		_ = conn.WriteJSON(map[string]any{"op": opReconnect})
	}))
	defer srv.Close()

	got := make(chan gatewayMessage, 1)
	g := &gatewayConn{
		botID:  "bot-1",
		token:  "tok",
		url:    "ws" + strings.TrimPrefix(srv.URL, "http"),
		dial:   gorillaDial,
		logger: slog.Default(),
		onMessage: func(_ context.Context, m gatewayMessage) error {
			got <- m
			return nil
		},
	}
	err := g.run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "reconnect") {
		t.Fatalf("run error = %v, want a reconnect error", err)
	}
	if !identified {
		t.Fatal("server never received IDENTIFY")
	}
	select {
	case m := <-got:
		if m.ID != "m1" || m.ChannelID != "ch-1" || m.Content != "hi" {
			t.Fatalf("message = %+v", m)
		}
	default:
		t.Fatal("MESSAGE_CREATE never reached onMessage")
	}
}

func TestGatewayHeartbeatKeepsSessionAlive(t *testing.T) {
	const heartbeatMillis = 80
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	received := make(chan struct{}, 1)
	g := gatewayTestServer(t, func(conn *websocket.Conn) {
		if err := conn.WriteJSON(map[string]any{"op": opHello, "d": gatewayHello{HeartbeatInterval: heartbeatMillis}}); err != nil {
			return
		}
		var frame gatewayPayload
		if err := conn.ReadJSON(&frame); err != nil || frame.Op != opIdentify {
			return
		}
		// Wait well past both the initial HELLO and a single session read
		// deadline. The only inbound traffic before dispatch is heartbeat ACKs.
		for range 8 {
			if err := conn.ReadJSON(&frame); err != nil || frame.Op != opHeartbeat {
				return
			}
			if err := conn.WriteJSON(gatewayPayload{Op: opHeartbeatAck}); err != nil {
				return
			}
		}
		_ = conn.WriteJSON(gatewayPayload{Op: opDispatch, T: "MESSAGE_CREATE", D: json.RawMessage(`{"id":"after-hello-timeout"}`)})
		// Keep reading until the client closes, so the server cannot cause
		// a successful client exit when the test cancels.
		for conn.ReadJSON(&frame) == nil {
			if conn.WriteJSON(gatewayPayload{Op: opHeartbeatAck}) != nil {
				return
			}
		}
	})
	g.helloTimeout = 300 * time.Millisecond
	g.onMessage = func(_ context.Context, msg gatewayMessage) error {
		if msg.ID == "after-hello-timeout" {
			received <- struct{}{}
		}
		return nil
	}
	result := make(chan error, 1)
	go func() { result <- g.run(ctx) }()
	select {
	case <-received:
	case err := <-result:
		t.Fatalf("ACKing gateway exited before late dispatch: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("ACKing gateway never delivered late dispatch")
	}
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("cancelled gateway returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not stop the ACKing gateway")
	}
}

func TestGatewayCancelUnblocksHello(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	connected := make(chan struct{})
	g := gatewayTestServer(t, func(conn *websocket.Conn) {
		// Send no frames. Only closing the client socket unblocks both reads.
		_, _, _ = conn.ReadMessage()
	})
	g.dial = func(ctx context.Context, url string) (*websocket.Conn, error) {
		conn, err := gorillaDial(ctx, url)
		if err == nil {
			close(connected)
		}
		return conn, err
	}
	g.helloTimeout = 5 * time.Second
	result := make(chan error, 1)
	go func() { result <- g.run(ctx) }()
	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		t.Fatal("gateway did not connect")
	}
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("cancelled HELLO returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not unblock the HELLO read")
	}
}

func gatewayTestServer(t *testing.T, serve func(*websocket.Conn)) *gatewayConn {
	t.Helper()
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
		serve(conn)
	}))
	t.Cleanup(srv.Close)
	return &gatewayConn{token: "tok", url: "ws" + strings.TrimPrefix(srv.URL, "http")}
}

func TestGatewayMissedACKClosesSocket(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	g := gatewayTestServer(t, func(conn *websocket.Conn) {
		if err := conn.WriteJSON(map[string]any{"op": opHello, "d": gatewayHello{HeartbeatInterval: 50}}); err != nil {
			return
		}
		var frame gatewayPayload
		if err := conn.ReadJSON(&frame); err != nil || frame.Op != opIdentify {
			return
		}
		for conn.ReadJSON(&frame) == nil {
			// Other dispatches can renew the read deadline. They are not ACKs.
			if conn.WriteJSON(gatewayPayload{Op: opDispatch, T: "READY"}) != nil {
				return
			}
		}
	})
	if err := g.run(ctx); err == nil || !strings.Contains(err.Error(), "heartbeat unacknowledged") {
		t.Fatalf("gateway returned %v, want missed heartbeat ACK", err)
	}
}
