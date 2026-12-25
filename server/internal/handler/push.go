package handler

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// Web Push registration (RC-568). Nothing is sent from here.

const (
	pushRequestMaxBytes = 8 << 10
	pushEndpointMaxLen  = 2048
)

// pushServiceHosts are the services browsers subscribe to (Chromium, Firefox,
// Safari, Edge). The server later POSTs to a stored endpoint, so user input is
// held to this list: no address, internal name or redirecting DNS record of the
// caller's own can be registered. A leading dot matches subdomains. A sender
// must still refuse redirects.
var pushServiceHosts = []string{
	"fcm.googleapis.com",
	"updates.push.services.mozilla.com",
	".push.apple.com",
	".notify.windows.com",
}

// pushConfig is the deployment's VAPID identity. Push is off unless all three
// values are set.
type pushConfig struct{ publicKey, privateKey, subject string }

func pushConfigFromEnv() pushConfig {
	return pushConfig{
		publicKey:  os.Getenv("MULTICA_VAPID_PUBLIC_KEY"),
		privateKey: os.Getenv("MULTICA_VAPID_PRIVATE_KEY"),
		subject:    os.Getenv("MULTICA_VAPID_SUBJECT"),
	}
}

func (c pushConfig) enabled() bool {
	return c.publicKey != "" && c.privateKey != "" && c.subject != ""
}

func validPushEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > pushEndpointMaxLen || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	// Only an IPv6 literal has a colon, and its zone can end in any suffix.
	if strings.Contains(host, ":") {
		return false
	}
	for _, allowed := range pushServiceHosts {
		if host == allowed || (strings.HasPrefix(allowed, ".") && strings.HasSuffix(host, allowed)) {
			return true
		}
	}
	return false
}

// pushKeyOK checks a browser key: base64url of the expected length.
func pushKeyOK(value string, length int) bool {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(value, "="))
	return err == nil && len(raw) == length
}

type pushSubscriptionRequest struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

type pushSubscriptionResponse struct {
	ID        string `json:"id"`
	Endpoint  string `json:"endpoint"`
	CreatedAt string `json:"created_at"`
}

// requestToken is the session token the auth middleware reads: header first,
// then cookie.
func requestToken(r *http.Request) string {
	if token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return token
	}
	if cookie, err := r.Cookie(auth.AuthCookieName); err == nil {
		return cookie.Value
	}
	return ""
}

// RequireLoginSession refuses every credential but a signed-in session.
func RequireLoginSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !middleware.IsLoginSession(r.Context()) {
			writeError(w, http.StatusForbidden, "this needs a signed-in session")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) GetPushConfig(w http.ResponseWriter, r *http.Request) {
	cfg, publicKey := pushConfigFromEnv(), ""
	if cfg.enabled() {
		publicKey = cfg.publicKey
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": cfg.enabled(), "public_key": publicKey})
}

func (h *Handler) ListPushSubscriptions(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	rows, err := h.Queries.ListPushSubscriptionsByUser(r.Context(), parseUUID(userID))
	if err != nil {
		slog.Warn("list push subscriptions failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to list subscriptions")
		return
	}
	out := make([]pushSubscriptionResponse, 0, len(rows))
	for _, row := range rows {
		out = append(out, pushSubscriptionResponse{ID: uuidToString(row.ID), Endpoint: row.Endpoint, CreatedAt: timestampToString(row.CreatedAt)})
	}
	writeJSON(w, http.StatusOK, out)
}

// UpsertPushSubscription registers the caller's browser. Repeating it keeps one
// row and refreshes the session expiry, which sliding renewal moves.
func (h *Handler) UpsertPushSubscription(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if !pushConfigFromEnv().enabled() {
		writeError(w, http.StatusServiceUnavailable, "push notifications are not configured")
		return
	}
	// The `sid` ties the device to this login, so that logout can remove it.
	claims, err := auth.ParseSessionToken(requestToken(r))
	sessionID, _ := claims["sid"].(string)
	expires := auth.SessionExpiry(claims)
	if err != nil || sessionID == "" || expires.IsZero() {
		writeError(w, http.StatusBadRequest, "push needs a signed-in browser session")
		return
	}
	var req pushSubscriptionRequest
	r.Body = http.MaxBytesReader(w, r.Body, pushRequestMaxBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !validPushEndpoint(req.Endpoint) {
		writeError(w, http.StatusBadRequest, "endpoint must be an https URL of a supported browser push service")
		return
	}
	if !pushKeyOK(req.Keys.P256dh, 65) || !pushKeyOK(req.Keys.Auth, 16) {
		writeError(w, http.StatusBadRequest, "invalid subscription keys")
		return
	}
	id, err := h.Queries.UpsertPushSubscription(r.Context(), db.UpsertPushSubscriptionParams{
		ID: dbid.NewV7(), UserID: parseUUID(userID), Endpoint: req.Endpoint, P256dh: req.Keys.P256dh, Auth: req.Keys.Auth,
		SessionID: sessionID, SessionValidUntil: pgtype.Timestamptz{Time: expires, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusConflict, "this endpoint is registered to another account")
		return
	}
	if err != nil {
		slog.Warn("save push subscription failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to save subscription")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": uuidToString(id)})
}

// DeletePushSubscription removes the caller's own device. Deleting what is
// already gone succeeds.
func (h *Handler) DeletePushSubscription(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	var req pushSubscriptionRequest
	r.Body = http.MaxBytesReader(w, r.Body, pushRequestMaxBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Endpoint == "" || strings.ContainsRune(req.Endpoint, 0) {
		writeError(w, http.StatusBadRequest, "endpoint is required")
		return
	}
	if err := h.Queries.DeletePushSubscriptionByEndpoint(r.Context(), db.DeletePushSubscriptionByEndpointParams{Endpoint: req.Endpoint, UserID: parseUUID(userID)}); err != nil {
		slog.Warn("delete push subscription failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to delete subscription")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// dropSessionPushSubscriptions removes the devices this login registered.
// SessionIDFromToken checks the signature and ignores expiry, so logging out
// with an expired session still cleans up.
func (h *Handler) dropSessionPushSubscriptions(r *http.Request) error {
	sessionID := auth.SessionIDFromToken(requestToken(r))
	if sessionID == "" {
		return nil
	}
	return h.Queries.DeletePushSubscriptionsBySession(r.Context(), sessionID)
}
