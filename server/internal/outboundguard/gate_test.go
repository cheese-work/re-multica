package outboundguard

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestDispatchChecksExactBatch(t *testing.T) {
	target := Target{Workspace: "workspace", Channel: "discord", Installation: "bot", Conversation: "room"}
	tests := []struct {
		name     string
		messages []string
		reason   Reason
	}{
		{"release", []string{"2.0.5-rc01 on a Pixel 6 Pro", "Tính năng AI agent đã có."}, ""},
		{"word boundary", []string{"Ship the finchkeeper feature."}, ""},
		{"issue", []string{"Xem **QA-41** nhé."}, IssueKey},
		{"full width issue", []string{"ＱＡ－４１"}, IssueKey},
		{"split issue", []string{"Follow QA-", "41 for context."}, IssueKey},
		{"split issue across padded chunks", []string{"Follow QA- ", " 41 for context."}, IssueKey},
		{"split name", []string{"Ask fin", "ch for context."}, InternalTerm},
		{"markdown and zero width", []string{"Ask F**in**\u200bch for context."}, InternalTerm},
		{"lookalike host", []string{"Host: buіld.example.test"}, InternalTerm},
		{"markdown destination", []string{"[Details](https://github.com/example/widgets/pull/123)"}, InternalLink},
		{"private address", []string{"Mở http://192.168.0.7:8080/docs"}, PrivateAddress},
		{"shared address first", []string{"Connect to 100.64.0.0."}, PrivateAddress},
		{"shared address last", []string{"Connect to 100.127.255.255."}, PrivateAddress},
		{"adjacent public addresses", []string{"Routes via 100.63.255.255 and 100.128.0.0."}, ""},
		{"secret", []string{"Token: " + "ghp_" + "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"}, Secret},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls, modelCalls := 0, 0
			gate := Gate{
				Terms: func(_ context.Context, workspace string) ([]Term, error) {
					if workspace != target.Workspace {
						t.Fatalf("lookup workspace = %q", workspace)
					}
					return []Term{{"issue_prefix", "QA"}, {"agent", "Finch"}, {"host", "build.example.test"}}, nil
				},
				Meaning: func(_ context.Context, channel string, _ []string) (bool, error) {
					if channel != target.Channel {
						t.Fatalf("model channel = %q", channel)
					}
					modelCalls++
					return true, nil
				},
			}
			draft := Draft{Target: target, Messages: tt.messages}
			reason, err := gate.Dispatch(t.Context(), draft, func(_ context.Context, delivery CheckedDelivery) error {
				calls++
				if delivery.Target() != target || !slices.Equal(delivery.Messages(), tt.messages) {
					t.Fatal("delivery differed from the draft")
				}
				return nil
			})
			if err != nil || reason != tt.reason {
				t.Fatalf("dispatch = (%q, %v), want (%q, nil)", reason, err, tt.reason)
			}
			wantCalls := 0
			if tt.reason == "" {
				wantCalls = 1
			}
			if calls != wantCalls || modelCalls != wantCalls {
				t.Fatalf("delivery calls = %d, meaning checks = %d, want %d each", calls, modelCalls, wantCalls)
			}
		})
	}
}

func TestDispatchFailsClosed(t *testing.T) {
	target := Target{Workspace: "workspace", Channel: "discord", Installation: "bot", Conversation: "room"}
	draft := Draft{Target: target, Messages: []string{"The release is available."}}
	gate := Gate{
		Terms: func(context.Context, string) ([]Term, error) { return nil, nil },
		Meaning: func(context.Context, string, []string) (bool, error) {
			return true, nil
		},
	}
	dispatch := func(_ context.Context, _ CheckedDelivery) error {
		t.Fatal("a held draft reached the adapter")
		return nil
	}

	failure := errors.New("unavailable")
	lookupDown := gate
	lookupDown.Terms = func(context.Context, string) ([]Term, error) { return nil, failure }
	meaningDown := gate
	meaningDown.Meaning = func(context.Context, string, []string) (bool, error) { return true, failure }
	unsure := gate
	unsure.Meaning = func(context.Context, string, []string) (bool, error) { return false, nil }
	media := draft
	media.HasMedia = true
	missingTarget := draft
	missingTarget.Target.Conversation = ""

	for _, tt := range []struct {
		name   string
		gate   Gate
		draft  Draft
		reason Reason
	}{
		{"unconfigured", Gate{}, draft, Unavailable},
		{"live terms down", lookupDown, draft, Unavailable},
		{"meaning check down", meaningDown, draft, Unavailable},
		{"meaning check unsure", unsure, draft, Meaning},
		{"media and embeds", gate, media, UnsupportedPayload},
		{"incomplete target", gate, missingTarget, InvalidDraft},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.gate.Dispatch(t.Context(), tt.draft, dispatch)
			if err != nil || got != tt.reason {
				t.Fatalf("dispatch = (%q, %v), want (%q, nil)", got, err, tt.reason)
			}
		})
	}
}

func TestDispatchUsesLiveTermsAndPreservesText(t *testing.T) {
	target := Target{Workspace: "workspace", Channel: "discord", Installation: "bot", Conversation: "room", EditMessage: "message"}
	draft := Draft{Target: target, Messages: []string{"Ask Pipit."}}
	var terms []Term
	gate := Gate{
		Terms: func(context.Context, string) ([]Term, error) { return terms, nil },
		Meaning: func(_ context.Context, _ string, messages []string) (bool, error) {
			messages[0] = "Different text"
			return true, nil
		},
	}
	adapterError := errors.New("delivery failed")
	calls := 0
	send := func(_ context.Context, d CheckedDelivery) error {
		calls++
		d.Messages()[0] = "Modified copy"
		if d.Messages()[0] != "Ask Pipit." || d.Target() != target {
			t.Fatal("the checked delivery was modified")
		}
		return adapterError
	}

	got, err := gate.Dispatch(t.Context(), draft, send)
	if got != "" || !errors.Is(err, adapterError) || calls != 1 {
		t.Fatalf("dispatch = (%q, %v), adapter calls = %d", got, err, calls)
	}
	terms = []Term{{"agent", "Pipit"}}
	got, err = gate.Dispatch(t.Context(), draft, send)
	if got != InternalTerm || err != nil || calls != 1 {
		t.Fatalf("refresh = (%q, %v), adapter calls = %d", got, err, calls)
	}
}
