package outboundguard

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func TestDispatchCauseWarning(t *testing.T) {
	if os.Getenv("MULTICA_CAUSE_POLICY_JSON") == "" {
		policy, err := os.ReadFile("../ciguard/testdata/cause.json")
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("MULTICA_CAUSE_POLICY_JSON", string(policy))
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	gate := Gate{
		Terms:   func(context.Context, string) ([]Term, error) { return nil, nil },
		Meaning: func(context.Context, string, []string) (bool, error) { return true, nil },
	}
	draft := Draft{Target: Target{Workspace: "space", Channel: "discord", Installation: "app", Conversation: "chat"}}
	for _, tc := range []struct {
		suffix string
		reason Reason
		warn   bool
	}{
		{"", "", true},
		{" Run #42", "", false},
		{" See http://192.168.0.7/", PrivateAddress, false},
	} {
		logs.Reset()
		draft.Messages = []string{"Most lik", "ely cause is canary." + tc.suffix}
		sends := 0
		reason, err := gate.Dispatch(t.Context(), draft, func(context.Context, CheckedDelivery) error { sends++; return nil })
		if err != nil || reason != tc.reason || (sends == 1) != (reason == "") {
			t.Fatalf("reason=%q err=%v sends=%d", reason, err, sends)
		}
		if strings.Contains(logs.String(), "Read the data") != tc.warn || strings.Contains(logs.String(), "canary") {
			t.Fatalf("incorrect warning or draft logged: %q", logs.String())
		}
	}
}
