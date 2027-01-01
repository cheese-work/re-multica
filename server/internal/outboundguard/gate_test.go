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
		{"vi password colon", []string{"Mật khẩu: Tevo@2026x"}, Secret},
		{"vi password la", []string{"Mật khẩu là Tevo@2026x"}, Secret},
		{"vi new password", []string{"Mật khẩu mới của bạn là Tevo@2026x"}, Secret},
		{"password is", []string{"Password is hunter2abc"}, Secret},
		{"password for user", []string{"The password for admin is: hunter2abc"}, Secret},
		{"markdown password", []string{"**Password** is hunter2abc"}, Secret},
		{"bare token", []string{"Token: 9f8a7b6c5d4e3f2a1b0c"}, Secret},
		{"login code is", []string{"Your login code is 482913"}, Secret},
		{"vi login code", []string{"Mã đăng nhập là 482913"}, Secret},
		{"vi otp", []string{"OTP của bạn là 482913"}, Secret},
		{"session cookie", []string{"Cookie: session=9f8a7b6c5d4e"}, Secret},
		{"lone word", []string{"Password: swordfish"}, Secret},
		{"lone word line", []string{"Password: swordfish\nSign in today."}, Secret},
		{"label with account annotation", []string{"Password: swordfish (admin account)"}, Secret},
		{"label with another sentence", []string{"Password: swordfish. Log in now."}, Secret},
		{"label with a passphrase", []string{"Password: correct horse battery staple"}, Secret},
		{"client secret with environment", []string{"client_secret: qwhzkdlmvnrtpsxy for prod"}, Secret},
		{"label with short password", []string{"Password: P@ss1 for the admin"}, Secret},
		{"password reset with value", []string{"Reset the password to swordfish today"}, Secret},
		{"status word in explicit assignment", []string{"Password: required"}, Secret},
		{"env assignment", []string{"DB_PASSWORD=swordfish now"}, Secret},
		{"qualified environment", []string{"Password for the staging server is hunter2abc"}, Secret},
		{"wifi assignment", []string{"Mật khẩu wifi là Tevo@2026x"}, Secret},
		{"wifi label", []string{"Mật khẩu wifi: Tevo@2026x"}, Secret},
		{"password change", []string{"Password was changed to swordfish"}, Secret},
		{"protect account", []string{"Your password has been reset to protect your account."}, ""},
		{"demo screen", []string{"The password for the demo is shown on screen."}, ""},
		{"demo value", []string{"The password for the demo is shown123."}, Secret},
		{"reset value", []string{"Your password has been reset to protect123."}, Secret},
		{"incorrect password", []string{"Your password is incorrect."}, ""},
		{"short password", []string{"Password is too short."}, ""},
		{"invalid token", []string{"Your token is invalid."}, ""},
		{"regain access", []string{"Reset your password to regain access."}, ""},
		{"moved token", []string{"We moved the token to a new header."}, ""},
		{"status in assignment", []string{"Password: incorrect."}, Secret},
		{"status with suffix", []string{"Your token is invalid.123"}, Secret},
		{"password prompt", []string{"Enter your password to continue."}, ""},
		{"password advice", []string{"Change your password to keep your account safe."}, ""},
		{"password rule", []string{"Password: at least 8 characters."}, ""},
		{"secret to", []string{"The secret to faster exports is batch mode."}, ""},
		{"vi password prompt", []string{"Nhập mật khẩu để tiếp tục."}, ""},
		{"vi password rule", []string{"Mật khẩu là bắt buộc."}, ""},
		{"token expired", []string{"Your token is expired."}, ""},
		{"login code prose", []string{"Your login code is on its way."}, ""},
		{"cookie notice", []string{"Cookie: we use it to keep you signed in."}, ""},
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
