package service

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/mail"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/multica-ai/multica/server/internal/publiclinks"
)

type EmailSettings struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Support string `json:"support"`
	Logo    string `json:"logo"`
	Footer  string `json:"footer"`
}

type SavedEmailSettings struct {
	EmailSettings
	Version  int64 `json:"version"`
	Fallback bool  `json:"fallback"`
}

func (v *EmailSettings) Validate() error {
	for _, field := range []*string{&v.Name, &v.Address, &v.Support, &v.Logo, &v.Footer} {
		if strings.ContainsAny(*field, "<>") || strings.ContainsFunc(*field, unicode.IsControl) || len(*field) > 512 {
			return errors.New("use plain text without line breaks, up to 512 bytes per field")
		}
		*field = strings.TrimSpace(*field)
	}
	if v.Address != "" {
		addr, err := emailSender(v.Address, false)
		if err != nil || addr.Address != v.Address {
			return errors.New("enter a sender email address")
		}
	}
	if v.Support != "" && !emailHTTPS(v.Support) {
		addr, err := mail.ParseAddress(v.Support)
		if err != nil || addr.Address != v.Support {
			return errors.New("enter a support email address or HTTPS URL")
		}
	}
	if v.Logo != "" && !emailHTTPS(v.Logo) {
		return errors.New("enter an HTTPS logo URL")
	}
	return nil
}

func emailHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil
}

func (s *EmailService) EmailDefaults() EmailSettings {
	defaults := EmailSettings{Name: "Multica", Support: publiclinks.SupportEmail()}
	if from, err := emailSender(s.fromEmail, s.smtpHost != ""); err == nil {
		defaults.Name, defaults.Address = from.Name, from.Address
	}
	return defaults
}

func (s *EmailService) SettingsSender(v EmailSettings) string {
	defaults := s.EmailDefaults()
	if v.Name != "" {
		defaults.Name = v.Name
	}
	if v.Address != "" {
		defaults.Address = v.Address
	}
	if defaults.Address == "" {
		return ""
	}
	return (&mail.Address{Name: defaults.Name, Address: defaults.Address}).String()
}

func (s *EmailService) SetEmailSettings(load func(context.Context) (SavedEmailSettings, error), fail func(context.Context, int64) error) {
	s.loadSettings, s.failSettings = load, fail
}

func (s *EmailService) emailSettings() SavedEmailSettings {
	if s.loadSettings != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if v, err := s.loadSettings(ctx); err == nil {
			return v
		}
	}
	return SavedEmailSettings{}
}

func (s *EmailService) TestEmail(to string, v EmailSettings, kind string) error {
	if s.smtpHost == "" && s.client == nil {
		return errors.New("no mail transport is configured")
	}
	subject, body := s.PreviewEmail(v, kind)
	return s.sendEmail(OutboundEmail{To: to, Subject: "[Test] " + subject, HTML: body}, s.SettingsSender(v))
}

func verificationEmail(code string, settings ...EmailSettings) (string, string) {
	const title = "Your verification code"
	rows := fmt.Sprintf(`<tr><td><h2>%s</h2><p style="font-size:32px;font-weight:700;letter-spacing:8px;">%s</p><p>This code expires in 10 minutes.</p><p>If you didn't request this code, you can safely ignore this email.</p></td></tr>`, title, html.EscapeString(code))
	return "Your Multica verification code", accountEmailLayout("en", title, rows, "", settings...)
}

func (s *EmailService) PreviewEmail(v EmailSettings, kind string) (string, string) {
	const code = "012345"
	at := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)
	switch kind {
	case "invitation":
		p := buildInvitationParams("", "", "Avery", "Example workspace", s.appURL+"/invite/example", v)
		return p.Subject, p.Html
	case "deletion":
		return buildAccountDeletionCodeEmail(AccountDeletionCodeEmail{Code: code, ExpiresIn: 10 * time.Minute}, s.appURL, v)
	case "deleted":
		return buildAccountDeletedEmail(AccountDeletedEmail{DeletedAt: at}, v)
	case "setup":
		return buildTwoFactorSetupCodeEmail(TwoFactorCodeEmail{Code: code, ExpiresIn: 10 * time.Minute}, s.appURL, v)
	case "notice":
		return buildTwoFactorNoticeEmail(TwoFactorNoticeEmail{At: at}, s.appURL, v)
	default:
		return verificationEmail(code, v)
	}
}
