package handler

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// CLI remote login (MUL-11130) signs in `multica login --remote` on a machine
// whose loopback address the browser cannot reach: SSH sessions, containers,
// cloud VMs. It is the copy/paste variant of the OAuth 2.0 authorization code
// flow with PKCE (RFC 7636):
//
//  1. The CLI generates a random PKCE verifier and prints
//     {app}/cli/authorize?code_challenge=BASE64URL(SHA256(verifier)).
//  2. The signed-in user explicitly authorizes the request in the browser. The
//     page calls CreateCLILoginCode, which stores SHA-256(code) bound to the
//     user and the challenge, and shows the code once.
//  3. The user pastes the code into the CLI, which calls ExchangeCLILoginCode
//     with the code and its verifier and receives a session token. The CLI
//     trades that for a personal access token exactly like the loopback flow.
//
// Security properties:
//   - The code carries 160 random bits, like a personal access token, and only
//     its digest is stored.
//   - The code alone is not a credential. Redeeming it needs the verifier,
//     which never leaves the CLI process that started the login, so a code
//     seen on a screen share, in a screenshot or in a clipboard history cannot
//     be redeemed by anyone else.
//   - A code is redeemed at most once and expires after cliLoginCodeTTL.
//   - Once a login through a link succeeds, the link mints no more codes for
//     cliLoginLinkUsedRetention: the page says it was used instead of showing
//     a code that no CLI holds the verifier for.
//   - Minting requires a primary sign-in session, as does IssueCliToken.

// cliLoginCodeTTL bounds how long a minted code stays redeemable. The user
// copies it right after authorizing, so a few minutes is plenty.
const cliLoginCodeTTL = 5 * time.Minute

// cliLoginCodeBytes is the code's entropy (160 bits).
const cliLoginCodeBytes = 20

// cliLoginCodeEncoding renders the code as 32 characters of A–Z and 2–7: no
// punctuation, so a double-click selects all of it, and case-insensitive, so
// a code retyped in lower case still matches.
var cliLoginCodeEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// cliLoginLinkUsedRetention is how long a successful login keeps its link
// from minting new codes. Afterwards the link mints codes again; they still
// cannot be redeemed, since the verifier left with the CLI that finished.
const cliLoginLinkUsedRetention = 24 * time.Hour

const invalidCLILoginCodeMessage = "invalid or expired code"

const cliLoginLinkUsedMessage = "this sign-in link has already been used; run multica login --remote again"

// cliLoginRequestBodyLimit caps both request bodies: they carry a 43-character
// challenge, or a 32-character code and a verifier of at most 128 characters.
const cliLoginRequestBodyLimit = 4 << 10

type CreateCLILoginCodeRequest struct {
	CodeChallenge string `json:"code_challenge"`
}

type CreateCLILoginCodeResponse struct {
	Code      string `json:"code"`
	ExpiresIn int    `json:"expires_in"`
}

type ExchangeCLILoginCodeRequest struct {
	Code         string `json:"code"`
	CodeVerifier string `json:"code_verifier"`
}

// CreateCLILoginCode mints a one-time code for `multica login --remote`,
// bound to the signed-in user and the CLI's PKCE challenge.
func (h *Handler) CreateCLILoginCode(w http.ResponseWriter, r *http.Request) {
	userID, ok := requirePrimarySessionMintingUser(w, r)
	if !ok {
		return
	}

	var req CreateCLILoginCodeRequest
	if !decodeCLILoginRequest(w, r, &req) {
		return
	}
	challenge := strings.TrimSpace(req.CodeChallenge)
	if !isPKCES256Challenge(challenge) {
		writeError(w, http.StatusBadRequest, "code_challenge must be a PKCE S256 challenge")
		return
	}

	raw := make([]byte, cliLoginCodeBytes)
	if _, err := rand.Read(raw); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate code")
		return
	}
	code := cliLoginCodeEncoding.EncodeToString(raw)

	// Keep the table down to live codes and recent used-link markers. Best
	// effort: a failed sweep only leaves rows that can no longer be redeemed.
	if err := h.Queries.DeleteExpiredCLILoginCodes(r.Context(), cliLoginLinkUsedRetention.Seconds()); err != nil {
		slog.Warn("cli-login-code: failed to sweep expired codes", append(logger.RequestAttrs(r), "error", err)...)
	}
	inserted, err := h.Queries.CreateCLILoginCode(r.Context(), db.CreateCLILoginCodeParams{
		CodeHash:                 auth.HashToken(code),
		UserID:                   parseUUID(userID),
		CodeChallenge:            challenge,
		TtlSeconds:               cliLoginCodeTTL.Seconds(),
		ConsumedRetentionSeconds: cliLoginLinkUsedRetention.Seconds(),
	})
	if err != nil {
		slog.Warn("cli-login-code: failed to store code", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to generate code")
		return
	}
	if inserted == 0 {
		writeError(w, http.StatusGone, cliLoginLinkUsedMessage)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, CreateCLILoginCodeResponse{
		Code:      code,
		ExpiresIn: int(cliLoginCodeTTL.Seconds()),
	})
}

// ExchangeCLILoginCode redeems a code minted by CreateCLILoginCode for a
// session token. It is public (the CLI has no credential yet) and
// rate-limited per IP at the router.
func (h *Handler) ExchangeCLILoginCode(w http.ResponseWriter, r *http.Request) {
	var req ExchangeCLILoginCodeRequest
	if !decodeCLILoginRequest(w, r, &req) {
		return
	}
	code := normalizeCLILoginCode(req.Code)
	challenge, ok := pkceS256ChallengeFromVerifier(req.CodeVerifier)
	if !ok || !isCLILoginCodeShape(code) {
		writeError(w, http.StatusBadRequest, invalidCLILoginCodeMessage)
		return
	}

	userUUID, err := h.Queries.ConsumeCLILoginCode(r.Context(), db.ConsumeCLILoginCodeParams{
		CodeHash:      auth.HashToken(code),
		CodeChallenge: challenge,
	})
	if err != nil {
		if isNotFound(err) {
			writeError(w, http.StatusBadRequest, invalidCLILoginCodeMessage)
			return
		}
		slog.Warn("cli-login-code: failed to redeem code", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to redeem code")
		return
	}

	user, err := h.Queries.GetUser(r.Context(), userUUID)
	if err != nil {
		if isNotFound(err) {
			writeError(w, http.StatusBadRequest, invalidCLILoginCodeMessage)
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	// The same gate as every other sign-in: an email taken off the access
	// allowlist after the code was minted cannot finish the login.
	if !auth.IsEmailAccessAllowed(user.Email) {
		writeError(w, http.StatusForbidden, ErrEmailNotAllowed.Error())
		return
	}

	tokenString, err := h.issueJWT(user, auth.SessionClientCLICode)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrTemporarilyDisabledUser):
			writeError(w, http.StatusForbidden, auth.TemporarilyDisabledUserError)
		case errors.Is(err, auth.ErrAccountDeleted):
			writeError(w, http.StatusBadRequest, invalidCLILoginCodeMessage)
		default:
			slog.Warn("cli-login-code: failed to issue JWT", append(logger.RequestAttrs(r), "error", err, "user_id", uuidToString(user.ID))...)
			writeError(w, http.StatusInternalServerError, "failed to generate token")
		}
		return
	}

	slog.Info("user logged in via cli login code", append(logger.RequestAttrs(r), "user_id", uuidToString(user.ID))...)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, LoginResponse{
		Token: tokenString,
		User:  h.userToResponse(user),
	})
}

// The legacy CLI flow exchanges a signed-in session for a PAT while the
// configuration write gate is off or logging.
func requireSessionMintingUser(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !middleware.IsLoginSession(r.Context()) {
		writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		return "", false
	}
	return requireUserID(w, r)
}

func requirePrimarySessionMintingUser(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !middleware.IsPrimaryLoginSession(r.Context()) {
		writeError(w, http.StatusForbidden, "sign in to Multica in your browser before connecting the CLI")
		return "", false
	}
	return requireUserID(w, r)
}

func normalizeCLILoginCode(code string) string {
	return strings.ToUpper(strings.TrimSpace(code))
}

func isCLILoginCodeShape(code string) bool {
	decoded, err := cliLoginCodeEncoding.DecodeString(code)
	return err == nil && len(decoded) == cliLoginCodeBytes
}

// isPKCES256Challenge reports whether s is an unpadded base64url SHA-256
// digest, the only challenge form the CLI sends.
func isPKCES256Challenge(s string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(decoded) == sha256.Size
}

// pkceS256ChallengeFromVerifier derives the S256 challenge for a verifier
// that satisfies RFC 7636 §4.1: 43–128 characters of [A-Za-z0-9-._~].
func pkceS256ChallengeFromVerifier(verifier string) (string, bool) {
	if len(verifier) < 43 || len(verifier) > 128 {
		return "", false
	}
	for i := 0; i < len(verifier); i++ {
		c := verifier[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~') {
			return "", false
		}
	}
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:]), true
}

func decodeCLILoginRequest(w http.ResponseWriter, r *http.Request, req any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, cliLoginRequestBodyLimit)).Decode(req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// StartCLIEnrollment starts an approval through /cli/authorize. The returned
// request ID is safe for the browser link. Only the initiating machine gets
// the polling secret, and the server stores its digest.
func (h *Handler) StartCLIEnrollment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		WorkspaceID string `json:"workspace_id"`
		HostLabel   string `json:"host_label"`
	}
	if !decodeCLILoginRequest(w, r, &req) {
		return
	}
	ws, ok := parseUUIDOrBadRequest(w, req.WorkspaceID, "workspace_id")
	if !ok {
		return
	}
	label := strings.TrimSpace(req.HostLabel)
	if label == "" || len(label) > 128 || strings.ContainsFunc(label, func(c rune) bool { return !unicode.IsPrint(c) }) {
		writeError(w, http.StatusBadRequest, "host_label must contain 1–128 printable bytes")
		return
	}

	ctx := r.Context()
	if err := h.Queries.DeleteExpiredCLIEnrollments(ctx, cliLoginLinkUsedRetention.Seconds()); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start enrollment")
		return
	}
	var raw [37]byte
	rand.Read(raw[:])
	code := cliLoginCodeEncoding.EncodeToString(raw[:5])
	secret := base64.RawURLEncoding.EncodeToString(raw[5:])
	id, err := h.Queries.CreateCLIEnrollment(ctx, db.CreateCLIEnrollmentParams{
		WorkspaceID: ws, HostLabel: label, MatchCode: code, SecretHash: auth.HashToken(secret),
		TtlSeconds: cliLoginCodeTTL.Seconds(),
	})
	if err != nil {
		writeCLIEnrollmentError(w, err, http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]string{
		"request_id": uuidToString(id), "match_code": code, "device_secret": secret,
	})
}

func (h *Handler) InspectCLIEnrollment(w http.ResponseWriter, r *http.Request) {
	h.reviewCLIEnrollment(w, r, false)
}

func (h *Handler) DecideCLIEnrollment(w http.ResponseWriter, r *http.Request) {
	h.reviewCLIEnrollment(w, r, true)
}

// The router supplies the workspace and requires runtime management
// permission. The request is bound again to that workspace in SQL.
func (h *Handler) reviewCLIEnrollment(w http.ResponseWriter, r *http.Request, decide bool) {
	if _, ok := requirePrimarySessionMintingUser(w, r); !ok {
		return
	}
	var req struct {
		RequestID string `json:"request_id"`
		MatchCode string `json:"match_code"`
		Decision  string `json:"decision"`
	}
	if !decodeCLILoginRequest(w, r, &req) {
		return
	}
	id, ok := parseUUIDOrBadRequest(w, req.RequestID, "request_id")
	if !ok {
		return
	}
	ctx := r.Context()
	ws := parseUUID(middleware.WorkspaceIDFromContext(ctx))
	w.Header().Set("Cache-Control", "no-store")
	if !decide {
		view, err := h.Queries.InspectCLIEnrollment(ctx, db.InspectCLIEnrollmentParams{ID: id, WorkspaceID: ws})
		if err != nil {
			writeCLIEnrollmentError(w, err, http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"host_label": view.HostLabel, "match_code": view.MatchCode})
		return
	}
	if req.Decision != "approved" && req.Decision != "denied" {
		writeError(w, http.StatusBadRequest, "decision must be approved or denied")
		return
	}
	status, err := h.Queries.DecideCLIEnrollment(ctx, db.DecideCLIEnrollmentParams{
		ID: id, WorkspaceID: ws, MatchCode: normalizeCLILoginCode(req.MatchCode), Status: req.Decision,
	})
	if err != nil {
		writeCLIEnrollmentError(w, err, http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": status})
}

func (h *Handler) PollCLIEnrollment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceSecret string `json:"device_secret"`
	}
	if !decodeCLILoginRequest(w, r, &req) {
		return
	}
	status, err := h.Queries.GetCLIEnrollmentStatus(r.Context(), auth.HashToken(req.DeviceSecret))
	if err != nil {
		writeCLIEnrollmentError(w, err, http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"status": status})
}

func writeCLIEnrollmentError(w http.ResponseWriter, err error, missingStatus int) {
	if isNotFound(err) {
		writeError(w, missingStatus, "enrollment request unavailable")
		return
	}
	writeError(w, http.StatusInternalServerError, "failed to process enrollment")
}
