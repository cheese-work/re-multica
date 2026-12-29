package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"os/exec"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/localenv"
)

const previewCertMinValidity = 7 * 24 * time.Hour

// Keep the private key in memory. Request the pair from the local Tailscale
// daemon so it can reuse its cache and renew as needed.
var tailscaleCert = func(ctx context.Context, host string) ([]byte, error) {
	return exec.CommandContext(ctx, "tailscale", "cert", "--cert-file=-", "--key-file=-", "--min-validity="+previewCertMinValidity.String(), host).Output()
}

// Owned by the environment report loop.
type environmentBridgeTLS struct {
	host        string
	expires     time.Time
	nextAttempt time.Time
}

func (s *environmentBridgeTLS) refresh(ctx context.Context, now time.Time, bridge *localenv.Bridge, logger *slog.Logger) {
	if !s.expires.IsZero() && !now.Before(s.expires) {
		bridge.SetCertificate(nil)
		s.expires = time.Time{}
	}
	if now.Before(s.nextAttempt) || s.expires.Sub(now) > previewCertMinValidity {
		return
	}
	s.nextAttempt = now.Add(5 * time.Minute)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cert, err := loadTailscaleCert(ctx, s.host, now)
	if err != nil {
		logger.Warn("environments: Tailscale preview certificate unavailable", "error", err)
		return
	}
	bridge.SetCertificate(cert)
	s.expires = cert.Leaf.NotAfter
}

func loadTailscaleCert(ctx context.Context, host string, now time.Time) (*tls.Certificate, error) {
	pem, err := tailscaleCert(ctx, host)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(pem, pem)
	if err != nil {
		return nil, err
	}
	if cert.Leaf == nil {
		cert.Leaf, err = x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			return nil, err
		}
	}
	if err := cert.Leaf.VerifyHostname(host); err != nil {
		return nil, err
	}
	if now.Before(cert.Leaf.NotBefore) || !now.Before(cert.Leaf.NotAfter) {
		return nil, errors.New("Tailscale preview certificate is outside its validity period")
	}
	return &cert, nil
}
