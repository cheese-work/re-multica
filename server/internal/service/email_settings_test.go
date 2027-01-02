package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/resend/resend-go/v2"
)

func TestEmailSettingsSenderFallback(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	t.Setenv("RESEND_FROM_EMAIL", "Server <default@example.test>")
	t.Setenv("RESEND_API_KEY", "example")
	svc := NewEmailService()
	sent := make(chan resend.SendEmailRequest, 8)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg resend.SendEmailRequest
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		sent <- msg
		w.Header().Set("Content-Type", "application/json")
		if msg.To[0] == "refused@example.test" || strings.Contains(msg.From, "rejected@example.test") {
			w.WriteHeader(422)
			fmt.Fprintln(w, `{"message":"sender declined"}`)
			return
		}
		fmt.Fprintln(w, `{"id":"test-message"}`)
	}))
	defer relay.Close()
	svc.client.BaseURL, _ = url.Parse(relay.URL)
	var cfg SavedEmailSettings
	svc.SetEmailSettings(func(context.Context) (SavedEmailSettings, error) { return cfg, nil }, func(_ context.Context, version int64) error {
		if version != cfg.Version {
			t.Fatalf("fallback updated version %d", version)
		}
		cfg.Fallback = true
		return nil
	})
	assertSender := func(want string) {
		t.Helper()
		select {
		case msg := <-sent:
			if !strings.Contains(msg.From, want) {
				t.Errorf("sender = %q, want %q", msg.From, want)
			}
		default:
			t.Fatal("no delivery attempt")
		}
	}
	if err := svc.SendVerificationCode("owner@example.test", "012345"); err != nil {
		t.Fatal(err)
	}
	assertSender("default@example.test")
	cfg = SavedEmailSettings{Version: 42, EmailSettings: EmailSettings{Name: "Example", Address: "rejected@example.test"}}
	if err := svc.TestEmail("owner@example.test", cfg.EmailSettings, "verification"); err == nil {
		t.Fatal("test sender rejection was hidden")
	}
	assertSender("rejected@example.test")
	if cfg.Fallback || len(sent) != 0 {
		t.Fatal("test delivery used fallback or changed live settings")
	}
	if err := svc.SendVerificationCode("refused@example.test", "012345"); err == nil {
		t.Fatal("expected refusal from both senders")
	}
	assertSender("rejected@example.test")
	assertSender("default@example.test")
	if cfg.Fallback {
		t.Fatal("refusing one recipient switched the whole server to the environment sender")
	}
	for range 2 {
		if err := svc.SendVerificationCode("owner@example.test", "012345"); err != nil {
			t.Fatal(err)
		}
		if !cfg.Fallback {
			t.Fatal("live failure did not record fallback")
		}
		if len(sent) == 2 {
			assertSender("rejected@example.test")
		}
		assertSender("default@example.test")
	}
	cfg = SavedEmailSettings{Version: 43, EmailSettings: EmailSettings{Address: "accepted@example.test"}}
	if err := svc.SendVerificationCode("owner@example.test", "012345"); err != nil {
		t.Fatal(err)
	}
	assertSender("accepted@example.test")
}
