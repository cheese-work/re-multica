package service

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/internal/publiclinks"
	"github.com/resend/resend-go/v2"
)

// maxSubjectFieldRunes bounds how much user-controlled text (workspace name,
// inviter name) can land in an email Subject. Prevents attackers from stuffing
// a full phishing pitch into a workspace name that gets sent from our domain.
const maxSubjectFieldRunes = 60

type EmailService struct {
	loadSettings    func(context.Context) (SavedEmailSettings, error)
	failSettings    func(context.Context, int64) error
	client          *resend.Client
	fromEmail       string
	appURL          string
	smtpHost        string
	smtpPort        string
	smtpUsername    string
	smtpPassword    string
	smtpTLSInsecure bool
	smtpTLSImplicit bool
	smtpEHLOName    string

	codeSenderMu  sync.RWMutex
	codeSender    func(to, code string) error
	accountSender func(OutboundEmail) error
}

// SetVerificationCodeSender installs an optional override for verification code
// delivery (intended for tests to capture generated codes without persisting
// plaintext in the database or logging them to stdout). Passing nil clears it.
func (s *EmailService) SetVerificationCodeSender(fn func(to, code string) error) {
	s.codeSenderMu.Lock()
	s.codeSender = fn
	s.codeSenderMu.Unlock()
}

type smtpAuthClient interface {
	Auth(smtp.Auth) error
	Extension(string) (bool, string)
}

type smtpClientAdapter struct {
	client *smtp.Client
}

func (a smtpClientAdapter) Auth(auth smtp.Auth) error {
	return a.client.Auth(auth)
}

func (a smtpClientAdapter) Extension(name string) (bool, string) {
	return a.client.Extension(name)
}

func isLocalhost(name string) bool {
	return name == "localhost" || name == "127.0.0.1" || name == "::1"
}

type loginAuth struct {
	username string
	password string
	host     string
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS && !isLocalhost(server.Name) {
		return "", nil, fmt.Errorf("unencrypted connection")
	}
	if server.Name != a.host {
		return "", nil, fmt.Errorf("wrong host name: %q does not match expected %q", server.Name, a.host)
	}
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}

	raw := strings.TrimSpace(string(fromServer))
	challenge := strings.ToLower(raw)
	if decoded, err := base64.StdEncoding.DecodeString(raw); err == nil {
		challenge = strings.ToLower(strings.TrimSpace(string(decoded)))
	}

	switch {
	case strings.Contains(challenge, "username") || strings.Contains(challenge, "user name"):
		return []byte(a.username), nil
	case strings.Contains(challenge, "password"):
		return []byte(a.password), nil
	default:
		return nil, fmt.Errorf("unexpected LOGIN challenge %q", raw)
	}
}

func smtpAuthWithFallback(c smtpAuthClient, host, username, password string) (bool, error) {
	ok, authLine := c.Extension("AUTH")
	mechs := strings.Fields(strings.ToUpper(authLine))
	supportsLogin := ok && slices.Contains(mechs, "LOGIN")
	if supportsLogin && !slices.Contains(mechs, "PLAIN") {
		return false, c.Auth(&loginAuth{username: username, password: password, host: host})
	}

	plainErr := c.Auth(smtp.PlainAuth("", username, password, host))
	if plainErr == nil {
		return false, nil
	}

	// 504 is the RFC 4954 reply for an unsupported mechanism; providers word
	// its text differently, so match the code rather than the message.
	var tpErr *textproto.Error
	is504 := errors.As(plainErr, &tpErr) && tpErr.Code == 504
	if !is504 && !strings.Contains(strings.ToLower(plainErr.Error()), "unrecognized authentication type") {
		return false, plainErr
	}

	if !supportsLogin {
		return false, plainErr
	}
	return true, plainErr
}

func resolveFromEmail(smtpHost string) string {
	resendFrom := strings.TrimSpace(os.Getenv("RESEND_FROM_EMAIL"))
	if from := strings.TrimSpace(os.Getenv("SMTP_FROM_EMAIL")); smtpHost != "" && from != "" {
		return from
	}
	return resendFrom
}

func emailAppURL() string {
	raw := strings.TrimSpace(os.Getenv("MULTICA_APP_URL"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("FRONTEND_ORIGIN"))
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || publiclinks.IsUpstreamHost(u.Hostname()) {
		return ""
	}
	return strings.TrimRight(u.String(), "/")
}

func emailSender(raw string, smtpEnabled bool) (*mail.Address, error) {
	addr, err := mail.ParseAddress(raw)
	if err != nil || strings.ContainsAny(raw, "\r\n") || publiclinks.IsUpstreamHost(addr.Address[strings.LastIndex(addr.Address, "@")+1:]) {
		if smtpEnabled {
			return nil, errors.New("SMTP_FROM_EMAIL or RESEND_FROM_EMAIL is required when SMTP_HOST is set")
		}
		return nil, errors.New("configure RESEND_FROM_EMAIL with an instance sender address")
	}
	if addr.Name == "" {
		addr.Name = "Multica"
	}
	return addr, nil
}

func (s *EmailService) openSMTPClient() (*smtp.Client, error) {
	addr := net.JoinHostPort(s.smtpHost, s.smtpPort)

	tlsCfg := &tls.Config{
		ServerName:         s.smtpHost,
		InsecureSkipVerify: s.smtpTLSInsecure, //nolint:gosec // opt-in via SMTP_TLS_INSECURE=true
	}

	var conn net.Conn
	var err error
	if s.smtpTLSImplicit {
		dialer := &net.Dialer{Timeout: 10 * time.Second}
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
	} else {
		conn, err = net.DialTimeout("tcp", addr, 10*time.Second)
	}
	if err != nil {
		return nil, fmt.Errorf("smtp dial %s: %w", addr, err)
	}
	if err = conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		conn.Close()
		return nil, fmt.Errorf("smtp set deadline: %w", err)
	}

	c, err := smtp.NewClient(conn, s.smtpHost)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("smtp client: %w", err)
	}

	if s.smtpEHLOName != "" {
		if err = c.Hello(s.smtpEHLOName); err != nil {
			c.Close()
			return nil, fmt.Errorf("smtp EHLO %s: %w", s.smtpEHLOName, err)
		}
	}

	if !s.smtpTLSImplicit {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err = c.StartTLS(tlsCfg); err != nil {
				c.Close()
				return nil, fmt.Errorf("smtp starttls: %w", err)
			}
		}
	}

	return c, nil
}

func NewEmailService() *EmailService {
	apiKey := os.Getenv("RESEND_API_KEY")
	smtpHost := strings.TrimSpace(os.Getenv("SMTP_HOST"))
	smtpPort := strings.TrimSpace(os.Getenv("SMTP_PORT"))
	if smtpPort == "" {
		smtpPort = "25"
	}
	smtpUsername := os.Getenv("SMTP_USERNAME")
	smtpPassword := os.Getenv("SMTP_PASSWORD")
	smtpTLSInsecure := os.Getenv("SMTP_TLS_INSECURE") == "true"
	from := resolveFromEmail(smtpHost)
	appURL := emailAppURL()
	if smtpHost != "" || apiKey != "" {
		if _, err := emailSender(from, smtpHost != ""); err != nil {
			slog.Error("EmailService: " + err.Error())
		}
		if appURL == "" {
			slog.Error("EmailService: configure MULTICA_APP_URL or FRONTEND_ORIGIN with an instance web URL")
		}
	}

	// EHLO/HELO name, only relevant on the SMTP relay send path. net/smtp defaults
	// to "localhost", which strict relays (e.g. smtp-relay.gmail.com) reject from a
	// public source. Fall back to the machine hostname when SMTP_EHLO_NAME is unset.
	// Resolved only in SMTP mode so the Resend/DEV paths never touch os.Hostname()
	// or emit its failure log.
	var smtpEHLOName string
	if smtpHost != "" {
		smtpEHLOName = strings.TrimSpace(os.Getenv("SMTP_EHLO_NAME"))
		if smtpEHLOName == "" {
			hostname, hostErr := os.Hostname()
			if hostErr != nil {
				// Empty name makes sendSMTP skip Hello() and fall back to net/smtp's
				// lazy "localhost" — which strict relays reject. Surface it so operators
				// know to set SMTP_EHLO_NAME explicitly.
				fmt.Printf("EmailService: os.Hostname() failed (%v); SMTP EHLO falls back to \"localhost\" — set SMTP_EHLO_NAME for strict relays\n", hostErr)
			}
			smtpEHLOName = hostname
		}
	}

	// SMTP_TLS=implicit forces an immediate TLS handshake on connect (SMTPS).
	// Required by providers like Aliyun enterprise mail that only offer port 465
	// SSL and do not advertise STARTTLS. Default (empty / "starttls") preserves
	// the prior STARTTLS-upgrade behavior.
	smtpTLSMode := strings.ToLower(strings.TrimSpace(os.Getenv("SMTP_TLS")))
	smtpTLSImplicit := smtpTLSMode == "implicit" || smtpTLSMode == "smtps" || smtpTLSMode == "ssl"
	if smtpTLSMode == "" && smtpPort == "465" {
		smtpTLSImplicit = true
	}
	if smtpTLSMode != "" && !smtpTLSImplicit && smtpTLSMode != "starttls" {
		fmt.Printf("EmailService: SMTP_TLS=%q not recognized, falling back to starttls\n", smtpTLSMode)
	}

	var client *resend.Client
	if apiKey != "" {
		client = resend.NewClient(apiKey)
	}

	switch {
	case smtpHost != "":
		tlsLabel := "starttls"
		if smtpTLSImplicit {
			tlsLabel = "implicit-tls"
		}
		fmt.Printf("EmailService: SMTP relay %s:%s (%s) from=%s\n", smtpHost, smtpPort, tlsLabel, from)
	case client != nil:
		fmt.Printf("EmailService: Resend API from=%s\n", from)
	default:
		fmt.Println("EmailService: DEV mode — codes printed to stdout (set MULTICA_DEV_VERIFICATION_CODE in .env for a fixed local code)")
	}

	return &EmailService{
		client:          client,
		fromEmail:       from,
		appURL:          appURL,
		smtpHost:        smtpHost,
		smtpPort:        smtpPort,
		smtpUsername:    smtpUsername,
		smtpPassword:    smtpPassword,
		smtpTLSInsecure: smtpTLSInsecure,
		smtpTLSImplicit: smtpTLSImplicit,
		smtpEHLOName:    smtpEHLOName,
	}
}

// sendSMTP delivers a multipart email via an SMTP server.
// Supports unauthenticated relay (SMTP_USERNAME empty) and authenticated SMTP.
// Upgrades to STARTTLS when advertised by the server.
// Set SMTP_TLS_INSECURE=true for self-signed or private CA certificates.
func (s *EmailService) sendSMTP(to, subject, htmlBody, rawFrom string) error {
	from, err := emailSender(rawFrom, true)
	if err != nil {
		return err
	}

	c, err := s.openSMTPClient()
	if err != nil {
		return err
	}
	defer c.Close()

	if s.smtpUsername != "" {
		fallbackToLogin, authErr := smtpAuthWithFallback(smtpClientAdapter{client: c}, s.smtpHost, s.smtpUsername, s.smtpPassword)
		if authErr != nil {
			if !fallbackToLogin {
				return fmt.Errorf("smtp auth: %w", authErr)
			}

			c.Close()
			c, err = s.openSMTPClient()
			if err != nil {
				return fmt.Errorf("smtp auth: plain auth failed (%v); login reconnect failed: %w", authErr, err)
			}
			defer c.Close()

			if err = c.Auth(&loginAuth{username: s.smtpUsername, password: s.smtpPassword, host: s.smtpHost}); err != nil {
				return fmt.Errorf("smtp auth: plain auth failed (%v); login auth fallback failed: %w", authErr, err)
			}
		}
	}

	encodedSubject := mime.QEncoding.Encode("utf-8", subject)
	msgID := fmt.Sprintf("<%d@%s>", time.Now().UnixNano(), s.smtpHost)
	var body strings.Builder
	parts := multipart.NewWriter(&body)
	for _, part := range []struct{ mime, content string }{
		{"text/plain", emailPlainText(htmlBody)},
		{"text/html", htmlBody},
	} {
		// The multipart and quoted-printable writers only write to memory here.
		w, _ := parts.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.mime + "; charset=UTF-8"},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		qp := quotedprintable.NewWriter(w)
		_, _ = qp.Write([]byte(part.content))
		_ = qp.Close()
	}
	_ = parts.Close()

	if err = c.Mail(from.Address); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}
	if err = c.Rcpt(to); err != nil {
		return fmt.Errorf("smtp RCPT TO <%s>: %w", to, err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	headers := "From: " + from.String() + "\r\n" +
		"To: " + to + "\r\n" +
		"Subject: " + encodedSubject + "\r\n" +
		"Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n" +
		"Message-ID: " + msgID + "\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=" + parts.Boundary() + "\r\n" +
		"\r\n"
	if _, err = fmt.Fprintf(w, "%s%s", headers, body.String()); err != nil {
		return fmt.Errorf("smtp write body: %w", err)
	}
	if err = w.Close(); err != nil {
		return fmt.Errorf("smtp end data: %w", err)
	}
	quitErr := c.Quit()
	if rawFrom == s.fromEmail {
		return quitErr
	}
	// A custom sender was accepted at DATA. A QUIT error must not retry delivery.
	return nil
}

// SendVerificationCode sends a one-time login code. The code is server-generated
// (6-digit numeric) so no user-controlled text reaches the email body here.
// Delivery priority: test override → SMTP relay → Resend API → stdout fallback
// (when no email backend is configured, preserving single-machine self-host
// log-based first sign-in; production deployments configure SMTP or Resend so
// this fallback is never reached).
func (s *EmailService) SendVerificationCode(to, code string) error {
	s.codeSenderMu.RLock()
	sender := s.codeSender
	s.codeSenderMu.RUnlock()
	if sender != nil {
		return sender(to, code)
	}

	settings := s.emailSettings()
	subject, body := verificationEmail(code, settings.EmailSettings)
	return s.deliverEmail(OutboundEmail{To: to, Subject: subject, HTML: body, Code: code},
		fmt.Sprintf("[DEV] Verification code for %s: %s", to, code), settings)
}

// SendInvitationEmail deep-links to the invitation on this instance.
func (s *EmailService) SendInvitationEmail(to, inviterName, workspaceName, invitationID string) error {
	if s.appURL == "" {
		return errors.New("email invitation requires MULTICA_APP_URL or FRONTEND_ORIGIN")
	}
	inviteURL := s.appURL + "/invite/" + url.PathEscape(invitationID)
	settings := s.emailSettings()
	params := buildInvitationParams(s.fromEmail, to, inviterName, workspaceName, inviteURL, settings.EmailSettings)
	return s.deliverEmail(OutboundEmail{To: to, Subject: params.Subject, HTML: params.Html},
		fmt.Sprintf("[DEV] Invitation email to %s: %s invited you to %s — %s", to, inviterName, workspaceName, inviteURL), settings)
}

// buildInvitationParams assembles the email request for an invitation.
// Separated from SendInvitationEmail so the sanitization behavior is unit-testable
// without needing to mock the Resend SDK or an SMTP server.
func buildInvitationParams(from, to, inviterName, workspaceName, inviteURL string, settings ...EmailSettings) *resend.SendEmailRequest {
	safeWorkspace := html.EscapeString(workspaceName)
	safeInviter := html.EscapeString(inviterName)
	subjectInviter := sanitizeSubjectField(inviterName)
	subjectWorkspace := sanitizeSubjectField(workspaceName)

	return &resend.SendEmailRequest{
		From:    from,
		To:      []string{to},
		Subject: fmt.Sprintf("%s invited you to %s on Multica", subjectInviter, subjectWorkspace),
		Html: accountEmailLayout("en", "Workspace invitation", fmt.Sprintf(
			`<tr><td><h2>You're invited to join %s</h2><p><strong>%s</strong> invited you to collaborate in the <strong>%s</strong> workspace on Multica.</p><p>%s</p><p>Sign in to accept or decline the invitation.</p></td></tr>`,
			safeWorkspace, safeInviter, safeWorkspace, emailButton(inviteURL, "Accept invitation")), "", settings...),
	}
}

// sanitizeSubjectField prepares user-controlled text for the email Subject line.
// Subject is not HTML-rendered, so HTML-escaping would leak literal entities
// (e.g. &lt;script&gt;) into the recipient's inbox. Instead strip control
// characters (defense in depth against header-injection-adjacent abuse even
// though Resend also filters CR/LF) and cap length so attackers can't stuff
// a full phishing subject into a workspace name.
func sanitizeSubjectField(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := b.String()
	if utf8.RuneCountInString(cleaned) <= maxSubjectFieldRunes {
		return cleaned
	}
	runes := []rune(cleaned)
	return string(runes[:maxSubjectFieldRunes-1]) + "…"
}
