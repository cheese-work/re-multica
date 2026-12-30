package auth

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// Passkeys (MUL-11964): a second factor, and a way to sign in on their own.
//
// A passkey is bound to a relying party ID, a domain name, and a browser only
// lets a page use it when the page's host is that domain or one below it, over
// HTTPS (plain HTTP is allowed on localhost). So a deployment reached by IP
// address or over plain HTTP cannot offer passkeys; it still has
// authenticator codes.

const (
	// PasskeyRPIDEnv overrides the relying party ID, which otherwise is the
	// host of the app URL. The override must cover the app URL or a trusted
	// origin. Changing it once passkeys exist makes them unusable.
	PasskeyRPIDEnv = "MULTICA_PASSKEY_RP_ID"

	// PasskeyCeremonyTTL is how long the browser has to answer a challenge.
	PasskeyCeremonyTTL = 5 * time.Minute

	passkeyRPDisplayName = "Multica"
)

// NewPasskeyRelyingParty uses the app URL's host as the default relying party
// ID. An explicit override can use the host or a parent domain of any eligible
// app or trusted origin. Only origins covered by the relying party ID can use
// passkeys. If no eligible origin is covered, passkeys stay unavailable.
func NewPasskeyRelyingParty(appURL, rpIDOverride string, trustedOrigins []string) (*webauthn.WebAuthn, error) {
	appOrigin, host, appErr := passkeyOrigin(appURL)
	rpID := strings.ToLower(strings.TrimSpace(rpIDOverride))
	if rpID == "" {
		if appErr != nil {
			return nil, fmt.Errorf("app URL %q: %w", appURL, appErr)
		}
		rpID = host
	}

	var origins []string
	if appErr == nil && hostWithinRelyingParty(host, rpID) {
		origins = append(origins, appOrigin)
	}
	for _, candidate := range trustedOrigins {
		origin, candidateHost, err := passkeyOrigin(candidate)
		if err == nil && hostWithinRelyingParty(candidateHost, rpID) && !slices.Contains(origins, origin) {
			origins = append(origins, origin)
		}
	}
	if len(origins) == 0 {
		return nil, fmt.Errorf("%s %q does not cover the app host or any trusted origin that can use passkeys", PasskeyRPIDEnv, rpID)
	}

	return webauthn.New(&webauthn.Config{
		RPID:          rpID,
		RPDisplayName: passkeyRPDisplayName,
		RPOrigins:     origins,
		// No attestation: which make of authenticator holds the key is not a
		// decision this server makes.
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			// Discoverable, so the passkey can sign in on its own: the
			// device has to find it without being told which account is
			// signing in. An authenticator that cannot store one refuses to
			// register here.
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
			// The fingerprint, face or PIN check is what makes holding the
			// device a factor separate from having the device unlocked in
			// front of someone else.
			UserVerification: protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: PasskeyCeremonyTTL, TimeoutUVD: PasskeyCeremonyTTL},
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: PasskeyCeremonyTTL, TimeoutUVD: PasskeyCeremonyTTL},
		},
	})
}

// passkeyOrigin returns the origin and lower-cased host of a URL a browser
// would let use passkeys: HTTPS on a domain name, or HTTP on localhost.
func passkeyOrigin(raw string) (origin, host string, err error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", "", err
	}
	host = strings.ToLower(parsed.Hostname())
	scheme := strings.ToLower(parsed.Scheme)
	switch {
	case host == "":
		return "", "", errors.New("no host")
	case net.ParseIP(host) != nil:
		return "", "", errors.New("passkeys need a domain name, not an IP address")
	case scheme == "https":
	case scheme == "http" && host == "localhost":
	default:
		return "", "", errors.New("passkeys need HTTPS")
	}
	return scheme + "://" + strings.ToLower(parsed.Host), host, nil
}

// hostWithinRelyingParty reports whether a page on host may use passkeys of
// the relying party rpID: the same name, or a name below it.
func hostWithinRelyingParty(host, rpID string) bool {
	return host == rpID || strings.HasSuffix(host, "."+rpID)
}
