package outboundguard

import (
	"context"
	"errors"
	"testing"
)

func TestClassifyMeaningDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		err            error
		hold           Reason
	}{
		{name: "clear", response: "CLEAR"},
		{name: "uncertain", response: "HOLD", hold: Meaning},
		{name: "malformed", response: "CLEAR because this is advice", hold: Unavailable},
		{name: "outage", response: "CLEAR", err: errors.New("provider offline"), hold: Unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := Draft{
				Target:   Target{Workspace: "workspace", Channel: "discord", Installation: "bot", Conversation: "private-target-id"},
				Messages: []string{"Bản phát hành đã sẵn sàng."},
			}
			classify := ClassifyMeaning(func(_ context.Context, model, policy, payload string) (string, error) {
				if model != "test-model" || policy != meaningPolicy ||
					payload != `{"channel":"discord","messages":["Bản phát hành đã sẵn sàng."]}` {
					t.Fatal("classifier request must contain only the channel type and exact draft")
				}
				return tc.response, tc.err
			}, "test-model")
			g := Gate{
				Terms:   func(context.Context, string) ([]Term, error) { return nil, nil },
				Meaning: classify,
			}
			var sent bool
			got, err := g.Dispatch(t.Context(), draft, func(context.Context, CheckedDelivery) error {
				sent = true
				return nil
			})
			if got != tc.hold || err != nil || sent != (tc.hold == "") {
				t.Fatalf("Dispatch = (%q, %v), sent=%t", got, err, sent)
			}
		})
	}
}
