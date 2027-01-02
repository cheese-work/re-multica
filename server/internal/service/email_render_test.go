package service

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/resend/resend-go/v2"
)

func TestRenderedEmail(t *testing.T) {
	for _, contact := range []string{"", "help@example.test", "https://support.example.test"} {
		t.Run("contact="+contact, func(t *testing.T) {
			envContact := contact
			if strings.HasPrefix(contact, "https:") {
				envContact = "environment@example.test"
			}
			t.Setenv("MULTICA_SUPPORT_EMAIL", envContact)
			t.Setenv("MULTICA_APP_URL", "https://workspace.example.test")
			t.Setenv("FRONTEND_ORIGIN", "https://wrong.example.test")
			t.Setenv("SMTP_HOST", "")
			t.Setenv("RESEND_FROM_EMAIL", "notify@example.test")
			t.Setenv("RESEND_API_KEY", "example")
			s := NewEmailService()
			var settings EmailSettings
			if contact != envContact {
				settings = EmailSettings{Support: contact, Name: "Mail operator", Address: "operator@example.test", Logo: "https://assets.example.test/logo.png", Footer: "Privacy & terms"}
				s.SetEmailSettings(func(context.Context) (SavedEmailSettings, error) {
					return SavedEmailSettings{EmailSettings: settings}, nil
				}, nil)
			}
			messages := make(chan resend.SendEmailRequest, 1)
			relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var received resend.SendEmailRequest
				if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				messages <- received
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintln(w, `{"id":"example"}`)
			}))
			defer relay.Close()
			s.client.BaseURL, _ = url.Parse(relay.URL)
			const recipient = "alex@example.test"
			when := time.Date(2026, 12, 30, 8, 40, 0, 0, time.UTC)
			const chatSettings = "/studio-north/settings?tab=profile&section=linked-chat-accounts"
			type emailCase struct {
				method, name, link string
				send               func() error
			}
			cases := []emailCase{
				{"SendVerificationCode", "sign-in", "", func() error { return s.SendVerificationCode(recipient, "123456") }},
				{"SendInvitationEmail", "invitation", "/invite/sample", func() error {
					return s.SendInvitationEmail(recipient, "Sam Rivera", "Studio North", "sample")
				}},
				{"SendAccountDeletionCode", "deletion-code", "/account/security", func() error {
					return s.SendAccountDeletionCode(AccountDeletionCodeEmail{To: recipient, Code: "123456", SoleMemberWorkspaces: []string{"Studio North"}})
				}},
				{"SendAccountDeletedEmail", "account-deleted", "", func() error {
					return s.SendAccountDeletedEmail(AccountDeletedEmail{To: recipient, DeletedAt: when, DeletedWorkspaces: []string{"Studio North"}})
				}},
				{"SendTwoFactorSetupCode", "two-step-code", "/account/security", func() error {
					return s.SendTwoFactorSetupCode(TwoFactorCodeEmail{To: recipient, Code: "123456"})
				}},
				{"SendChannelAccountLinkedEmail", "chat-account-linked", chatSettings, func() error {
					return s.SendChannelAccountLinkedEmail(ChannelAccountLinkedEmail{
						To: recipient, Platform: "slack", AccountID: "U123", WorkspaceName: "Studio North", At: when,
						SettingsURL: "https://workspace.example.test" + chatSettings,
					})
				}},
			}
			for _, event := range slices.Sorted(maps.Keys(twoFactorEmailEn.notices)) {
				cases = append(cases, emailCase{"SendTwoFactorNotice", strings.ReplaceAll(string(event), "_", "-"), "/account/security", func() error {
					return s.SendTwoFactorNotice(TwoFactorNoticeEmail{To: recipient, Event: event, At: when, RecoveryCodesLeft: 3})
				}})
			}
			// Test delivery renders the submitted preview settings before they are saved.
			for _, kind := range []string{"verification", "invitation", "deletion", "deleted", "setup", "notice"} {
				cases = append(cases, emailCase{"TestEmail", "test-" + kind, "", func() error {
					return s.TestEmail(recipient, settings, kind)
				}})
			}
			covered := make(map[string]bool, len(cases))
			for _, message := range cases {
				covered[message.method] = true
			}
			// Any new public entry point must be exercised or explicitly classified as non-delivering.
			serviceType := reflect.TypeOf(s)
			for i := 0; i < serviceType.NumMethod(); i++ {
				name := serviceType.Method(i).Name
				switch name {
				case "EmailDefaults", "SettingsSender", "PreviewEmail", "SetEmailSettings", "SetVerificationCodeSender", "SetAccountEmailSender":
				default:
					if !covered[name] {
						t.Errorf("EmailService.%s needs a render case", name)
					}
				}
			}
			for _, message := range cases {
				t.Run(message.name, func(t *testing.T) {
					if err := message.send(); err != nil {
						t.Fatal(err)
					}
					var received resend.SendEmailRequest
					select {
					case received = <-messages:
					default:
						t.Fatal("email was not delivered")
					}
					if dir := os.Getenv("MULTICA_TEST_EMAIL_PREVIEW_DIR"); dir != "" && contact == "" {
						if err := os.WriteFile(filepath.Join(dir, message.name+".html"), []byte(received.Html), 0600); err != nil {
							t.Fatal(err)
						}
					}
					if strings.Contains(strings.ToLower(received.From+received.Subject+received.Html+received.Text), "multica.ai") {
						t.Error("outbound email references upstream")
					}
					if contact != envContact && (!strings.Contains(received.From, "operator@example.test") ||
						!strings.Contains(received.From, "Mail operator") || !strings.Contains(received.Html, "https://assets.example.test/logo.png") ||
						!strings.Contains(received.Text, "Privacy & terms") || strings.Contains(received.Html, envContact)) {
						t.Error("email did not use the instance settings")
					}
					want := contact
					if want == "" {
						want = "the owner of your workspace"
					}
					if !strings.Contains(received.Html, want) || !strings.Contains(received.Text, want) {
						t.Errorf("missing support contact %q", want)
					}
					if message.link != "" {
						link := "https://workspace.example.test" + message.link
						if !strings.Contains(received.Html, html.EscapeString(link)) || !strings.Contains(received.Text, link) {
							t.Errorf("missing instance link %s", link)
						}
					}
				})
			}
		})
	}
}

// Scan source as well as the fixtures above. An upstream template added
// without a fixture still cannot introduce an upstream address or URL.
func TestMailSourcesDoNotReferenceUpstream(t *testing.T) {
	for _, glob := range []string{
		"*.go",
		"../../../packages/views/locales/*/settings.json",
		"../../../.env.example",
		"../../../docker-compose.selfhost.yml",
		"../../../deploy/helm/multica/values.yaml",
	} {
		files, err := filepath.Glob(glob)
		if err != nil || len(files) == 0 {
			t.Fatalf("no files matched %q: %v", glob, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			body, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(string(body), "\n") {
				switch {
				case strings.HasSuffix(file, ".yml"), strings.HasSuffix(file, ".yaml"), strings.HasSuffix(file, ".example"):
					lower := strings.ToLower(line)
					if !strings.Contains(lower, "from_email") && !strings.Contains(lower, "fromemail") {
						continue
					}
				}
				if strings.Contains(strings.ToLower(line), "multica.ai") {
					t.Errorf("%s references the upstream email domain", file)
				}
			}
		}
	}
}

func TestEmailRejectsMissingOrUpstreamConfig(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	t.Setenv("RESEND_API_KEY", "test")
	t.Setenv("FRONTEND_ORIGIN", "")
	for _, from := range []string{"", "Notifications <noreply@multica.ai>"} {
		t.Setenv("RESEND_FROM_EMAIL", from)
		t.Setenv("MULTICA_APP_URL", "https://workspace.example.test")
		s := NewEmailService()
		s.client.BaseURL = &url.URL{Scheme: "http", Host: "127.0.0.1:1"}
		if err := s.SendVerificationCode("alex@example.test", "123456"); err == nil || !strings.Contains(err.Error(), "RESEND_FROM_EMAIL") {
			t.Fatalf("sender misconfiguration should fail before delivery: %v", err)
		}
	}
	t.Setenv("RESEND_FROM_EMAIL", "notify@example.test")
	for _, appURL := range []string{"", "https://auth.multica.ai"} {
		t.Setenv("MULTICA_APP_URL", appURL)
		s := NewEmailService()
		s.client.BaseURL = &url.URL{Scheme: "http", Host: "127.0.0.1:1"}
		if err := s.SendInvitationEmail("alex@example.test", "Sam", "Studio", "sample"); err == nil || !strings.Contains(err.Error(), "MULTICA_APP_URL") {
			t.Fatalf("app URL misconfiguration should fail before delivery: %v", err)
		}
	}
}
