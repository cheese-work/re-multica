package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/qoderruntime"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	// AgentGitIdentityModeBot executes managed-repo remote operations via the
	// workspace GitHub App bot, authors commits as "<AgentName> (Multica)", and
	// attributes human triggerers via Co-authored-by trailers.
	AgentGitIdentityModeBot = "bot"
	// AgentGitIdentityModeHost preserves the legacy host-machine Git identity
	// and credentials for backward compatibility on existing workspaces.
	AgentGitIdentityModeHost = "host"

	agentGitIdentityModeKey = "agent_git_identity_mode"
	maxGitIdentityFieldLen  = 255

	githubAppSlugCacheTTL         = 15 * time.Minute
	githubBotUserCacheTTL         = 1 * time.Hour
	githubBotLookupFailureBackoff = 30 * time.Second
)

type ttlCacheEntry[T any] struct {
	value      T
	hasValue   bool
	expiresAt  time.Time
	retryAfter time.Time
}

type inflightLookup[T any] struct {
	done  chan struct{}
	value T
	ok    bool
}

// ttlSingleflightCache caches values with TTL, stale-while-error fallback,
// per-key singleflight coalescing of concurrent refreshes, and monotonic lock-
// protected updates so a slower failed lookup can never overwrite a fresher
// successful entry with a stale pre-fetch snapshot (MUL-11664).
type ttlSingleflightCache[T any] struct {
	mu       sync.Mutex
	entries  map[string]ttlCacheEntry[T]
	inflight map[string]*inflightLookup[T]
}

func newTTLSingleflightCache[T any]() *ttlSingleflightCache[T] {
	return &ttlSingleflightCache[T]{
		entries:  make(map[string]ttlCacheEntry[T]),
		inflight: make(map[string]*inflightLookup[T]),
	}
}

func (c *ttlSingleflightCache[T]) GetCached(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || !e.hasValue {
		var zero T
		return zero, false
	}
	return e.value, true
}

// Get returns a fresh cached value or coalesces concurrent refreshes for key.
// fetch returns (value, cacheTTL, ok). When ok is true, value is stored for
// cacheTTL; when ok is false (transient failure), any existing fresher entry
// is preserved (stale-while-error) with a retryAfter backoff.
func (c *ttlSingleflightCache[T]) Get(
	ctx context.Context,
	key string,
	backoff time.Duration,
	fetch func(context.Context) (T, time.Duration, bool),
) (T, bool) {
	now := githubIdentityNow()
	c.mu.Lock()
	cur := c.entries[key]
	if cur.hasValue && now.Before(cur.expiresAt) {
		c.mu.Unlock()
		return cur.value, true
	}
	if now.Before(cur.retryAfter) {
		c.mu.Unlock()
		return cur.value, cur.hasValue
	}
	if call, waiting := c.inflight[key]; waiting {
		c.mu.Unlock()
		return waitInflight(ctx, call, cur.value, cur.hasValue)
	}
	call := &inflightLookup[T]{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	go func() {
		defer close(call.done)
		reqCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		val, ttl, ok := fetch(reqCtx)
		doneNow := githubIdentityNow()

		c.mu.Lock()
		latest := c.entries[key]
		if ok {
			if ttl <= 0 {
				ttl = backoff
			}
			c.entries[key] = ttlCacheEntry[T]{
				value:     val,
				hasValue:  true,
				expiresAt: doneNow.Add(ttl),
			}
			call.value, call.ok = val, true
		} else if latest.hasValue && doneNow.Before(latest.expiresAt) {
			// A newer successful lookup already populated the cache: never clobber it.
			call.value, call.ok = latest.value, true
		} else {
			c.entries[key] = ttlCacheEntry[T]{
				value:      latest.value,
				hasValue:   latest.hasValue,
				retryAfter: doneNow.Add(backoff),
			}
			call.value, call.ok = latest.value, latest.hasValue
		}
		if c.inflight[key] == call {
			delete(c.inflight, key)
		}
		c.mu.Unlock()
	}()

	return waitInflight(ctx, call, cur.value, cur.hasValue)
}

func waitInflight[T any](ctx context.Context, call *inflightLookup[T], fallback T, hasFallback bool) (T, bool) {
	if ctx == nil {
		<-call.done
		return call.value, call.ok
	}
	select {
	case <-call.done:
		return call.value, call.ok
	case <-ctx.Done():
		return fallback, hasFallback
	}
}

type botUserLookup struct {
	userID   int64
	login    string
	verified bool
	rejected bool
}

var (
	githubIdentityNow = time.Now

	githubAppSlugCache     = newTTLSingleflightCache[string]()
	githubBotUserCache     = newTTLSingleflightCache[botUserLookup]()
	githubBotUserByIDCache = newTTLSingleflightCache[botUserLookup]()

	// githubAppBotUserIDs maps an App cache key (`base|appID|keyHash`) to its
	// live-verified numeric GitHub Bot User ID. A GitHub App's Bot User ID is
	// immutable across App renames, so retaining it per App ensures a rename
	// combined with a transient /users outage never resurrects a falsified
	// GITHUB_APP_BOT_USER_ID override (MUL-11664).
	githubAppBotUserIDsMu sync.RWMutex
	githubAppBotUserIDs   = make(map[string]int64)
)

func verifiedAppBotUserID(appCacheKey string) (int64, bool) {
	if appCacheKey == "" {
		return 0, false
	}
	githubAppBotUserIDsMu.RLock()
	id, ok := githubAppBotUserIDs[appCacheKey]
	githubAppBotUserIDsMu.RUnlock()
	return id, ok && id > 0
}

func recordVerifiedAppBotUserID(appCacheKey string, userID int64) {
	if appCacheKey == "" || userID <= 0 {
		return
	}
	githubAppBotUserIDsMu.Lock()
	githubAppBotUserIDs[appCacheKey] = userID
	githubAppBotUserIDsMu.Unlock()
}

// usableOfflineBotUserID reports whether an unverified GITHUB_APP_BOT_USER_ID
// override is safe to use as an offline fallback. When it equals GITHUB_APP_ID,
// an operator almost certainly pasted the App ID into the Bot User ID variable,
// so we refuse it as an unverified fallback and degrade to github@multica.ai.
func usableOfflineBotUserID(overrideID int64) bool {
	if overrideID <= 0 {
		return false
	}
	if appID, ok := parsePositiveInt64Env("GITHUB_APP_ID"); ok && overrideID == appID {
		return false
	}
	return true
}

// workspaceAgentGitIdentityMode extracts the workspace's agent Git identity mode.
// Absent or unknown values default to AgentGitIdentityModeHost so existing
// workspaces upgrade without unexpected identity or credential changes.
func workspaceAgentGitIdentityMode(settings json.RawMessage) string {
	if len(settings) == 0 {
		return AgentGitIdentityModeHost
	}
	var parsed struct {
		Mode string `json:"agent_git_identity_mode"`
	}
	if err := json.Unmarshal(settings, &parsed); err != nil {
		return AgentGitIdentityModeHost
	}
	if parsed.Mode == AgentGitIdentityModeBot {
		return AgentGitIdentityModeBot
	}
	return AgentGitIdentityModeHost
}

func validateAgentGitIdentityModeSetting(incoming map[string]any) error {
	raw, exists := incoming[agentGitIdentityModeKey]
	if !exists || raw == nil {
		return nil
	}
	mode, ok := raw.(string)
	if !ok || (mode != AgentGitIdentityModeBot && mode != AgentGitIdentityModeHost) {
		return fmt.Errorf("%s must be %q or %q", agentGitIdentityModeKey, AgentGitIdentityModeBot, AgentGitIdentityModeHost)
	}
	return nil
}

func isValidGitHubAppSlug(slug string) bool {
	if slug == "" || len(slug) > maxGitIdentityFieldLen {
		return false
	}
	return !strings.ContainsAny(slug, " \t\r\n\x00/<>@")
}

func isValidGitHubBotLogin(login string) bool {
	if login == "" || len(login) > maxGitIdentityFieldLen {
		return false
	}
	if strings.ContainsAny(login, " \t\r\n\x00/<>@") {
		return false
	}
	return strings.HasSuffix(strings.ToLower(login), "[bot]")
}

func githubAppSlugCacheKey() (string, bool) {
	appID := strings.TrimSpace(os.Getenv("GITHUB_APP_ID"))
	pemKey := strings.TrimSpace(os.Getenv("GITHUB_APP_PRIVATE_KEY"))
	if appID == "" || pemKey == "" {
		return "", false
	}
	keySum := sha256.Sum256([]byte(pemKey))
	base := strings.TrimRight(githubAPIBase, "/")
	return base + "|" + appID + "|" + hex.EncodeToString(keySum[:4]), true
}

func parsePositiveInt64Env(key string) (int64, bool) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// effectiveGitHubAppSlug returns the authoritative live GitHub App slug from
// GET /app when App JWT credentials are configured, falling back to
// GITHUB_APP_SLUG when App auth is unavailable or the lookup fails.
func effectiveGitHubAppSlug(ctx context.Context) string {
	if canonical := resolveCanonicalGitHubAppSlug(ctx); canonical != "" {
		return canonical
	}
	return githubAppSlug()
}

// resolveCanonicalGitHubAppSlug queries GET /app with an App JWT to obtain the
// live App slug from GitHub. This prevents stale GITHUB_APP_SLUG values after
// an App rename from minting mismatched commit author emails that GitHub's
// squash-merge turns into ghost Co-authored-by trailers (MUL-11664).
func resolveCanonicalGitHubAppSlug(ctx context.Context) string {
	cacheKey, ok := githubAppSlugCacheKey()
	if !ok {
		return ""
	}
	base := strings.TrimRight(githubAPIBase, "/")
	slug, found := githubAppSlugCache.Get(ctx, cacheKey, githubBotLookupFailureBackoff, func(reqCtx context.Context) (string, time.Duration, bool) {
		appJWT, err := signGitHubAppJWT(githubIdentityNow())
		if err != nil || appJWT == "" {
			if err != nil {
				slog.DebugContext(reqCtx, "github canonical app slug: sign App JWT failed", "error", err)
			}
			return "", 0, false
		}
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/app", nil)
		if err != nil {
			return "", 0, false
		}
		setGitHubAPIHeaders(req, appJWT)
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			slog.DebugContext(reqCtx, "github canonical app slug lookup failed", "error", err)
			return "", 0, false
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
			return "", 0, false
		}
		var payload struct {
			Slug string `json:"slug"`
		}
		if err := json.NewDecoder(io.LimitReader(res.Body, 16<<10)).Decode(&payload); err != nil {
			return "", 0, false
		}
		resolved := strings.TrimSpace(payload.Slug)
		if !isValidGitHubAppSlug(resolved) {
			return "", 0, false
		}
		if envSlug := githubAppSlug(); envSlug != "" && envSlug != resolved {
			slog.WarnContext(reqCtx, "github: live App slug differs from GITHUB_APP_SLUG; using canonical slug",
				"env_slug", envSlug,
				"canonical_slug", resolved,
			)
		}
		return resolved, githubAppSlugCacheTTL, true
	})
	if !found {
		return ""
	}
	return slug
}

// githubBotIdentityCached returns the best known bot login and noreply email
// using only in-memory caches and environment variables — making ZERO outbound
// network calls. Task claim uses this so a slow or unreachable GitHub API never
// stalls batch task claiming; live calibration runs at actual repo checkout
// time in IssueDaemonGitHubRepoToken (MUL-11664).
func githubBotIdentityCached() (botLogin, botEmail string) {
	appCacheKey, hasAppKey := githubAppSlugCacheKey()
	var canonicalSlug string
	if hasAppKey {
		if cached, found := githubAppSlugCache.GetCached(appCacheKey); found {
			canonicalSlug = cached
		}
	}
	slug := canonicalSlug
	if slug == "" {
		slug = githubAppSlug()
	}
	overrideID, hasOverride := parsePositiveInt64Env("GITHUB_APP_BOT_USER_ID")
	base := strings.TrimRight(githubAPIBase, "/")

	if slug != "" {
		expectedLogin := slug + "[bot]"
		if byLogin, found := githubBotUserCache.GetCached(base + "|" + strings.ToLower(expectedLogin)); found && byLogin.verified {
			return byLogin.login, fmt.Sprintf("%d+%s@users.noreply.github.com", byLogin.userID, byLogin.login)
		}
		if hasAppKey {
			if verifiedID, ok := verifiedAppBotUserID(appCacheKey); ok {
				return expectedLogin, fmt.Sprintf("%d+%s@users.noreply.github.com", verifiedID, expectedLogin)
			}
		}
		if hasOverride {
			if byID, found := githubBotUserByIDCache.GetCached(fmt.Sprintf("%s|%d", base, overrideID)); found {
				if byID.rejected {
					return expectedLogin, "github@multica.ai"
				}
				if byID.verified {
					if canonicalSlug != "" && !strings.EqualFold(byID.login, canonicalSlug+"[bot]") {
						return expectedLogin, "github@multica.ai"
					}
					return byID.login, fmt.Sprintf("%d+%s@users.noreply.github.com", overrideID, byID.login)
				}
			}
			if !usableOfflineBotUserID(overrideID) {
				return expectedLogin, "github@multica.ai"
			}
			return expectedLogin, fmt.Sprintf("%d+%s@users.noreply.github.com", overrideID, expectedLogin)
		}
		return expectedLogin, "github@multica.ai"
	}

	if hasOverride {
		if byID, found := githubBotUserByIDCache.GetCached(fmt.Sprintf("%s|%d", base, overrideID)); found {
			if byID.rejected {
				return "multica[bot]", "github@multica.ai"
			}
			if byID.verified {
				return byID.login, fmt.Sprintf("%d+%s@users.noreply.github.com", overrideID, byID.login)
			}
		}
		if !usableOfflineBotUserID(overrideID) {
			return "multica[bot]", "github@multica.ai"
		}
		return "multica[bot]", fmt.Sprintf("%d+multica[bot]@users.noreply.github.com", overrideID)
	}
	return "multica[bot]", "github@multica.ai"
}

// githubBotIdentity returns the canonical display login and noreply email for
// the configured Multica GitHub App bot. GitHub requires the bot account's
// numeric GitHub User ID (not the GitHub App ID) and current live App slug in
// `<user_id>+<slug>[bot]@users.noreply.github.com`.
// Resolution order:
//  1. Canonical App slug from GET /app (falls back to GITHUB_APP_SLUG)
//  2. Live verified Bot account via GET /users/{slug}[bot] (overrides any
//     mismatched GITHUB_APP_BOT_USER_ID and records the immutable Bot User ID
//     for this App across future renames)
//  3. Previously verified Bot User ID for this same App when /users/{slug}[bot]
//     is transiently unavailable (e.g. right after an App rename during an outage)
//  4. When no App-verified Bot ID exists and GITHUB_APP_BOT_USER_ID is set,
//     verify the ID via GET /user/{id}: accept verified matching Bots, reject
//     proven non-Bot/missing/mismatched IDs, and allow offline fallback only on
//     transient lookup errors when the override does not match GITHUB_APP_ID
//  5. Safe fallback "github@multica.ai"
func githubBotIdentity(ctx context.Context) (botLogin, botEmail string) {
	appCacheKey, hasAppKey := githubAppSlugCacheKey()
	canonicalSlug := resolveCanonicalGitHubAppSlug(ctx)
	slug := canonicalSlug
	if slug == "" {
		slug = githubAppSlug()
	}
	overrideID, hasOverride := parsePositiveInt64Env("GITHUB_APP_BOT_USER_ID")

	if slug != "" {
		expectedLogin := slug + "[bot]"
		if byLogin, ok := resolveGitHubBotUser(ctx, expectedLogin); ok && byLogin.verified {
			if hasAppKey && canonicalSlug != "" {
				recordVerifiedAppBotUserID(appCacheKey, byLogin.userID)
			}
			if hasOverride && overrideID != byLogin.userID {
				slog.WarnContext(ctx, "github: GITHUB_APP_BOT_USER_ID does not match live bot user ID; using canonical bot user ID",
					"override_id", overrideID,
					"canonical_user_id", byLogin.userID,
					"bot_login", byLogin.login,
				)
			}
			return byLogin.login, fmt.Sprintf("%d+%s@users.noreply.github.com", byLogin.userID, byLogin.login)
		}
		if hasAppKey {
			if verifiedID, ok := verifiedAppBotUserID(appCacheKey); ok {
				return expectedLogin, fmt.Sprintf("%d+%s@users.noreply.github.com", verifiedID, expectedLogin)
			}
		}
		if hasOverride {
			byID, idOK := resolveGitHubBotUserByID(ctx, overrideID)
			if idOK {
				if byID.rejected {
					slog.WarnContext(ctx, "github: ignoring falsified GITHUB_APP_BOT_USER_ID (missing or non-Bot account)",
						"override_id", overrideID,
						"bot_login", expectedLogin,
					)
					return expectedLogin, "github@multica.ai"
				}
				if byID.verified {
					if canonicalSlug != "" && !strings.EqualFold(byID.login, canonicalSlug+"[bot]") {
						slog.WarnContext(ctx, "github: ignoring GITHUB_APP_BOT_USER_ID belonging to a different bot",
							"override_id", overrideID,
							"override_bot_login", byID.login,
							"canonical_bot_login", canonicalSlug+"[bot]",
						)
						return expectedLogin, "github@multica.ai"
					}
					if hasAppKey && canonicalSlug != "" {
						recordVerifiedAppBotUserID(appCacheKey, overrideID)
					}
					return byID.login, fmt.Sprintf("%d+%s@users.noreply.github.com", overrideID, byID.login)
				}
			}
			if !usableOfflineBotUserID(overrideID) {
				slog.WarnContext(ctx, "github: ignoring unverified GITHUB_APP_BOT_USER_ID equal to GITHUB_APP_ID",
					"override_id", overrideID,
					"bot_login", expectedLogin,
				)
				return expectedLogin, "github@multica.ai"
			}
			// Transient lookup failure: GitHub could not falsify the override, so
			// use it as an offline fallback (never falling back to GITHUB_APP_ID).
			return expectedLogin, fmt.Sprintf("%d+%s@users.noreply.github.com", overrideID, expectedLogin)
		}
		return expectedLogin, "github@multica.ai"
	}

	if hasOverride {
		byID, idOK := resolveGitHubBotUserByID(ctx, overrideID)
		if idOK {
			if byID.rejected {
				slog.WarnContext(ctx, "github: ignoring falsified GITHUB_APP_BOT_USER_ID (missing or non-Bot account)",
					"override_id", overrideID,
				)
				return "multica[bot]", "github@multica.ai"
			}
			if byID.verified {
				return byID.login, fmt.Sprintf("%d+%s@users.noreply.github.com", overrideID, byID.login)
			}
		}
		if !usableOfflineBotUserID(overrideID) {
			return "multica[bot]", "github@multica.ai"
		}
		return "multica[bot]", fmt.Sprintf("%d+multica[bot]@users.noreply.github.com", overrideID)
	}
	return "multica[bot]", "github@multica.ai"
}

func resolveGitHubBotUser(ctx context.Context, botLogin string) (botUserLookup, bool) {
	base := strings.TrimRight(githubAPIBase, "/")
	cacheKey := base + "|" + strings.ToLower(botLogin)
	return githubBotUserCache.Get(ctx, cacheKey, githubBotLookupFailureBackoff, func(reqCtx context.Context) (botUserLookup, time.Duration, bool) {
		endpoint := base + "/users/" + url.PathEscape(botLogin)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
		if err != nil {
			return botUserLookup{}, 0, false
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "multica")
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			slog.DebugContext(reqCtx, "github bot user id lookup failed", "bot_login", botLogin, "error", err)
			return botUserLookup{}, 0, false
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusNotFound {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
			return botUserLookup{rejected: true}, githubBotLookupFailureBackoff, true
		}
		if res.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
			return botUserLookup{}, 0, false
		}
		var payload struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
			Type  string `json:"type"`
		}
		if err := json.NewDecoder(io.LimitReader(res.Body, 16<<10)).Decode(&payload); err != nil || payload.ID <= 0 {
			return botUserLookup{}, 0, false
		}
		if payload.Type != "" && !strings.EqualFold(payload.Type, "Bot") {
			return botUserLookup{rejected: true}, githubBotLookupFailureBackoff, true
		}
		resolvedLogin := botLogin
		if trimmed := strings.TrimSpace(payload.Login); trimmed != "" {
			if !isValidGitHubBotLogin(trimmed) {
				return botUserLookup{rejected: true}, githubBotLookupFailureBackoff, true
			}
			resolvedLogin = trimmed
		}
		return botUserLookup{
			userID:   payload.ID,
			login:    resolvedLogin,
			verified: true,
		}, githubBotUserCacheTTL, true
	})
}

func resolveGitHubBotUserByID(ctx context.Context, userID int64) (botUserLookup, bool) {
	base := strings.TrimRight(githubAPIBase, "/")
	cacheKey := fmt.Sprintf("%s|%d", base, userID)
	return githubBotUserByIDCache.Get(ctx, cacheKey, githubBotLookupFailureBackoff, func(reqCtx context.Context) (botUserLookup, time.Duration, bool) {
		endpoint := fmt.Sprintf("%s/user/%d", base, userID)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
		if err != nil {
			return botUserLookup{}, 0, false
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "multica")
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			slog.DebugContext(reqCtx, "github bot login lookup by id failed", "user_id", userID, "error", err)
			return botUserLookup{}, 0, false
		}
		defer res.Body.Close()
		if res.StatusCode == http.StatusNotFound {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
			return botUserLookup{rejected: true}, githubBotLookupFailureBackoff, true
		}
		if res.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<10))
			return botUserLookup{}, 0, false
		}
		var payload struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
			Type  string `json:"type"`
		}
		if err := json.NewDecoder(io.LimitReader(res.Body, 16<<10)).Decode(&payload); err != nil {
			return botUserLookup{}, 0, false
		}
		login := strings.TrimSpace(payload.Login)
		if payload.ID != userID || !strings.EqualFold(payload.Type, "Bot") || !isValidGitHubBotLogin(login) {
			return botUserLookup{rejected: true}, githubBotLookupFailureBackoff, true
		}
		return botUserLookup{
			userID:   userID,
			login:    login,
			verified: true,
		}, githubBotUserCacheTTL, true
	})
}

func githubNoreplyEmail(userID pgtype.Int8, login pgtype.Text) *string {
	if !userID.Valid || userID.Int64 <= 0 || !login.Valid {
		return nil
	}
	trimmed := strings.TrimSpace(login.String)
	if trimmed == "" {
		return nil
	}
	v := fmt.Sprintf("%d+%s@users.noreply.github.com", userID.Int64, trimmed)
	return &v
}

// effectiveUserGitIdentity returns the user's confirmed Git co-author name and
// email. It never falls back to the Multica login email so private or mismatched
// login emails are never written into Git commits.
func effectiveUserGitIdentity(displayName string, ghUserID pgtype.Int8, ghLogin, gitName, gitEmail pgtype.Text) (name, email string) {
	if gitEmail.Valid && strings.TrimSpace(gitEmail.String) != "" {
		email = strings.TrimSpace(gitEmail.String)
	} else if noreply := githubNoreplyEmail(ghUserID, ghLogin); noreply != nil {
		email = *noreply
	}
	if email == "" {
		return "", ""
	}
	if gitName.Valid && strings.TrimSpace(gitName.String) != "" {
		name = strings.TrimSpace(gitName.String)
	} else {
		name = strings.TrimSpace(displayName)
	}
	if name == "" && ghLogin.Valid {
		name = strings.TrimSpace(ghLogin.String)
	}
	return name, email
}

func validateGitIdentityName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if utf8.RuneCountInString(trimmed) > maxGitIdentityFieldLen {
		return "", fmt.Errorf("git_name exceeds %d characters", maxGitIdentityFieldLen)
	}
	if strings.ContainsAny(trimmed, "\r\n\x00<>") {
		return "", errors.New("git_name contains disallowed characters")
	}
	return trimmed, nil
}

func validateGitIdentityEmail(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if utf8.RuneCountInString(trimmed) > maxGitIdentityFieldLen {
		return "", fmt.Errorf("git_email exceeds %d characters", maxGitIdentityFieldLen)
	}
	if strings.ContainsAny(trimmed, "\r\n\x00<> \t") {
		return "", errors.New("invalid git_email")
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr == nil || addr.Address != trimmed || !strings.Contains(trimmed, "@") {
		return "", errors.New("invalid git_email")
	}
	return trimmed, nil
}

func isGitHubUserIdentityOAuthConfigured() bool {
	return githubAppClientID() != "" && githubAppClientSecret() != "" && githubWebhookSecret() != ""
}

const githubUserIdentityStatePrefix = "user:"

// signGitHubUserIdentityState binds a user ID to a personal GitHub OAuth flow
// using the existing App callback route (/api/github/setup). The "user:" prefix
// keeps it disjoint from workspace installation states.
func signGitHubUserIdentityState(userID string, desktop bool) (string, error) {
	secret := githubWebhookSecret()
	if secret == "" {
		return "", errors.New("github integration is not configured")
	}
	nonceBytes := make([]byte, 12)
	if _, err := rand.Read(nonceBytes); err != nil {
		return "", err
	}
	nonce := strconv.FormatInt(time.Now().Unix(), 10) + "-" + hex.EncodeToString(nonceBytes)
	if desktop {
		nonce = "desktop-" + nonce
	}
	payload := githubUserIdentityStatePrefix + userID + "." + nonce
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	return payload + "." + hex.EncodeToString(mac.Sum(nil)), nil
}

func verifyGitHubUserIdentityState(token string) (userID, connectionID string, desktop bool, ok bool) {
	secret := githubWebhookSecret()
	if secret == "" || !strings.HasPrefix(token, githubUserIdentityStatePrefix) {
		return "", "", false, false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", "", false, false
	}
	payload := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	if !hmac.Equal([]byte(hex.EncodeToString(mac.Sum(nil))), []byte(parts[2])) {
		return "", "", false, false
	}
	connectionID = parts[1]
	desktop = strings.HasPrefix(connectionID, "desktop-")
	timestamp, _, found := strings.Cut(strings.TrimPrefix(connectionID, "desktop-"), "-")
	issuedAt, err := strconv.ParseInt(timestamp, 10, 64)
	if !found || err != nil {
		return "", "", false, false
	}
	age := time.Since(time.Unix(issuedAt, 0))
	if age > 15*time.Minute || age < -time.Minute {
		return "", "", false, false
	}
	userID = strings.TrimPrefix(parts[0], githubUserIdentityStatePrefix)
	if userID == "" {
		return "", "", false, false
	}
	return userID, connectionID, desktop, true
}

func profileGitIdentitySettingsURL(frontend string) string {
	return strings.TrimRight(frontend, "/") + "/settings?tab=profile&section=git-identity"
}

// MyGitHubConnect (GET /api/me/github/connect) returns the GitHub OAuth URL
// for linking the caller's personal GitHub identity (login + noreply email).
// Uses the existing GitHub App callback URL so operators do not need to add a
// second OAuth callback URL to their GitHub App configuration.
func (h *Handler) MyGitHubConnect(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if !isGitHubUserIdentityOAuthConfigured() {
		writeJSON(w, http.StatusOK, GitHubConnectResponse{Configured: false})
		return
	}
	state, err := signGitHubUserIdentityState(userID, r.URL.Query().Get("desktop") == "1")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to sign state")
		return
	}
	authURL := fmt.Sprintf(
		"%s/login/oauth/authorize?client_id=%s&state=%s",
		strings.TrimRight(githubOAuthBase, "/"),
		url.QueryEscape(githubAppClientID()),
		url.QueryEscape(state),
	)
	parts := strings.Split(state, ".")
	writeJSON(w, http.StatusOK, GitHubConnectResponse{
		URL:          authURL,
		Configured:   true,
		ConnectionID: parts[1],
	})
}

// DisconnectMyGitHub (DELETE /api/me/github) unlinks the caller's personal
// GitHub login and noreply email while preserving any explicit manual git_name
// or git_email override.
func (h *Handler) DisconnectMyGitHub(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	updated, err := h.Queries.ClearUserGitHubIdentity(r.Context(), parseUUID(userID))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to disconnect GitHub identity")
		return
	}
	writeJSON(w, http.StatusOK, h.userToResponse(updated))
}

func writeDesktopGitHubUserIdentityPage(w http.ResponseWriter, status int, title, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!doctype html><html lang="en"><meta charset="utf-8"><title>%s</title><body><h1>%s</h1><p>%s</p></body></html>`, title, title, message)
}

// handleGitHubUserIdentityCallback completes personal GitHub identity linking
// when /api/github/setup receives a signed "user:..." state. The temporary
// user OAuth token is only used to read GET /user and is revoked immediately.
func (h *Handler) handleGitHubUserIdentityCallback(w http.ResponseWriter, r *http.Request, frontend, userID, code string, desktop bool) {
	targetURL := profileGitIdentitySettingsURL(frontend)
	fail := func(errorCode string) {
		if desktop {
			writeDesktopGitHubUserIdentityPage(w, http.StatusBadRequest, "GitHub link failed", "Could not link your GitHub account. Return to Multica and try again. You can close this tab.")
			return
		}
		http.Redirect(w, r, targetURL+"&github_error="+url.QueryEscape(errorCode), http.StatusFound)
	}
	if strings.TrimSpace(code) == "" {
		fail("missing_authorization")
		return
	}
	uUUID, err := parseStrictUUID(userID)
	if err != nil {
		fail("invalid_state")
		return
	}
	clientID, clientSecret := githubAppClientID(), githubAppClientSecret()
	if clientID == "" || clientSecret == "" {
		fail("verification_failed")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 15 * time.Second}
	userToken, err := exchangeGitHubUserCode(ctx, client, clientID, clientSecret, code)
	if err != nil {
		slog.WarnContext(r.Context(), "github user identity: code exchange failed", "error", err)
		fail("verification_failed")
		return
	}
	defer revokeGitHubUserToken(client, clientID, clientSecret, userToken)

	var ghUser struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	if err := getGitHubOwnershipJSON(ctx, client, "/user", userToken, &ghUser); err != nil || ghUser.ID <= 0 || strings.TrimSpace(ghUser.Login) == "" {
		slog.WarnContext(r.Context(), "github user identity: fetch /user failed", "error", err)
		fail("verification_failed")
		return
	}
	if _, err := h.Queries.UpdateUserGitHubIdentity(r.Context(), db.UpdateUserGitHubIdentityParams{
		ID:           uUUID,
		GithubUserID: pgtype.Int8{Int64: ghUser.ID, Valid: true},
		GithubLogin:  pgtype.Text{String: strings.TrimSpace(ghUser.Login), Valid: true},
	}); err != nil {
		slog.WarnContext(r.Context(), "github user identity: persist failed", "user_id", userID, "error", err)
		fail("persist_failed")
		return
	}
	if desktop {
		writeDesktopGitHubUserIdentityPage(w, http.StatusOK, "GitHub linked", "Return to Multica to see your updated Git identity. You can close this tab.")
		return
	}
	http.Redirect(w, r, targetURL+"&github_linked=1", http.StatusFound)
}

type daemonGitHubRepoTokenRequest struct {
	Draft    *protocol.DraftReservationRequest `json:"draft,omitempty"`
	Purpose  string                            `json:"purpose,omitempty"`
	Profile  string                            `json:"profile,omitempty"`
	TaskID   string                            `json:"task_id,omitempty"`
	RepoURL  string                            `json:"repo_url,omitempty"`
	RepoURLs []string                          `json:"repo_urls,omitempty"`

	ReadGrant bool `json:"read_grant,omitempty"`
}

type daemonGitHubRepoTokenResponse struct {
	RepositorySelection string `json:"repository_selection,omitempty"`
	Managed             bool   `json:"managed"`
	ReadGrant           bool   `json:"read_grant,omitempty"`
	PermissionsMissing  bool   `json:"permissions_missing,omitempty"`
	Token               string `json:"token,omitempty"`
	BotLogin            string `json:"bot_login,omitempty"`
	BotEmail            string `json:"bot_email,omitempty"`
	Owner               string `json:"owner,omitempty"`
	Repo                string `json:"repo,omitempty"`
}

// parseGitHubOwnerRepo parses a GitHub HTTPS or SSH remote URL into lowercase
// owner and repository names. Non-GitHub hosts return ok=false.
func parseGitHubOwnerRepo(rawURL string) (owner, repo string, ok bool) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", "", false
	}
	var pathPart string
	if strings.HasPrefix(trimmed, "git@github.com:") {
		pathPart = strings.TrimPrefix(trimmed, "git@github.com:")
	} else {
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return "", "", false
		}
		if !strings.EqualFold(parsed.Hostname(), "github.com") {
			return "", "", false
		}
		pathPart = strings.TrimPrefix(parsed.Path, "/")
	}
	pathPart = strings.TrimSuffix(strings.TrimSuffix(pathPart, "/"), ".git")
	segments := strings.Split(pathPart, "/")
	if len(segments) != 2 || segments[0] == "" || segments[1] == "" {
		return "", "", false
	}
	if !validGitHubName(segments[0]) || !validGitHubName(segments[1]) {
		return "", "", false
	}
	return strings.ToLower(segments[0]), strings.ToLower(segments[1]), true
}

func createRepositoriesInstallationToken(ctx context.Context, appJWT string, installationID int64, owner string, repos []string, optional map[string]string, readGrant bool) (repositoriesInstallationToken, error) {
	var grant repositoriesInstallationToken
	mint := func(permissions map[string]string) (string, error) {
		var err error
		grant, err = requestRepositoriesInstallationToken(ctx, appJWT, installationID, owner, repos, permissions)
		return grant.Token, err
	}
	if readGrant {
		_, err := mint(githubReadPermissions)
		return grant, err
	}
	_, err := mintWithGrantedPermissions(ctx, appJWT, installationID, optional, mint)
	return grant, err
}

// repositoriesInstallationToken is what GitHub answered for a multi-repository
// token request.
type repositoriesInstallationToken struct {
	RepositorySelection string
	Token               string
	ExpiresAt           time.Time
	Permissions         map[string]string
	OwnerID             int64
	OwnerType           string
	Repository          string
}

func requestRepositoriesInstallationToken(ctx context.Context, appJWT string, installationID int64, owner string, repos []string, permissions map[string]string) (repositoriesInstallationToken, error) {
	grant, err := requestRepositoryInstallationGrant(ctx, appJWT, installationID, owner, repos, permissions)
	if err != nil {
		return repositoriesInstallationToken{}, err
	}
	return grant, nil
}

// requestRepositoryInstallationGrant retains a returned token on a scope
// mismatch so task-bound mints can schedule its revocation.
func requestRepositoryInstallationGrant(ctx context.Context, appJWT string, installationID int64, owner string, repos []string, permissions map[string]string) (repositoriesInstallationToken, error) {
	return requestGitHubInstallationToken(ctx, appJWT, installationID, owner, repos, permissions, false)
}

func requestGitHubInstallationToken(ctx context.Context, appJWT string, installationID int64, owner string, repos []string, permissions map[string]string, installationWide bool) (repositoriesInstallationToken, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	endpoint := fmt.Sprintf("%s/app/installations/%d/access_tokens", strings.TrimRight(githubAPIBase, "/"), installationID)
	scope := map[string]any{"permissions": permissions}
	if !installationWide {
		scope["repositories"] = repos
	}
	body, err := json.Marshal(scope)
	if err != nil {
		return repositoriesInstallationToken{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return repositoriesInstallationToken{}, err
	}
	setGitHubAPIHeaders(req, appJWT)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		slog.WarnContext(ctx, "github: create multi-repo installation token request failed", "error", err)
		return repositoriesInstallationToken{}, errors.New("cannot reach GitHub to create a repository installation token")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 16<<10))
		if res.StatusCode >= 400 && res.StatusCode < 500 && res.StatusCode != 408 && res.StatusCode != 429 {
			var refusal struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(raw, &refusal) == nil && strings.Contains(strings.ToLower(refusal.Message), "permissions requested are not granted") {
				return repositoriesInstallationToken{}, errGitHubAppPermissionsNotGranted
			}
			return repositoriesInstallationToken{}, errGitHubRepositoryNotCovered
		}
		return repositoriesInstallationToken{}, fmt.Errorf("create multi-repo installation token: github status %d", res.StatusCode)
	}
	var payload struct {
		RepositorySelection string            `json:"repository_selection"`
		Token               string            `json:"token"`
		ExpiresAt           time.Time         `json:"expires_at"`
		Permissions         map[string]string `json:"permissions"`
		Repositories        []struct {
			Name  string `json:"name"`
			Owner struct {
				Login string `json:"login"`
				ID    int64  `json:"id"`
				Type  string `json:"type"`
			} `json:"owner"`
		} `json:"repositories"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, githubAPIResponseLimit)).Decode(&payload); err != nil {
		return repositoriesInstallationToken{}, fmt.Errorf("decode repository installation token: %w", err)
	}
	if payload.Token == "" {
		return repositoriesInstallationToken{}, errors.New("github returned an empty repository installation token")
	}
	grant := repositoriesInstallationToken{
		Token: payload.Token, ExpiresAt: payload.ExpiresAt, Permissions: payload.Permissions,
		RepositorySelection: payload.RepositorySelection,
	}
	// The CI watcher requests the entire owner installation.
	if installationWide {
		for _, repo := range payload.Repositories {
			if !strings.EqualFold(repo.Owner.Login, owner) {
				if err := revokeGitHubInstallationToken(client, payload.Token); err != nil {
					slog.ErrorContext(ctx, "GitHub CI watcher token revocation failed", "installation_id", installationID)
				}
				return repositoriesInstallationToken{}, errors.New("GitHub installation token owner mismatch")
			}
		}
		return grant, nil
	}
	allowed := make(map[string]struct{}, len(repos))
	for _, r := range repos {
		allowed[strings.ToLower(r)] = struct{}{}
	}
	if len(payload.Repositories) == 0 || len(payload.Repositories) > len(allowed) {
		return grant, fmt.Errorf("repository installation token scope mismatch for owner %s", owner)
	}
	for _, granted := range payload.Repositories {
		if !strings.EqualFold(granted.Owner.Login, owner) {
			return grant, fmt.Errorf("repository installation token owner mismatch for %s", owner)
		}
		if _, ok := allowed[strings.ToLower(granted.Name)]; !ok {
			return grant, fmt.Errorf("repository installation token included unrequested repo %s/%s", granted.Owner.Login, granted.Name)
		}
	}
	first := payload.Repositories[0]
	grant.OwnerID = first.Owner.ID
	grant.OwnerType = first.Owner.Type
	grant.Repository = first.Owner.Login + "/" + first.Name
	return grant, nil
}

func (h *Handler) issueWorkspaceRepositoriesToken(ctx context.Context, workspaceID, owner string, repos []string, readGrant bool, isolatedPermissions map[string]string, beforeMint func() error) (repositoriesInstallationToken, error) {
	ws, err := parseStrictUUID(workspaceID)
	if err != nil {
		return repositoriesInstallationToken{}, qoderruntime.ErrGitHubAppNotCovered
	}
	appJWT, err := signGitHubAppJWT(time.Now())
	if err != nil {
		return repositoriesInstallationToken{}, fmt.Errorf("sign GitHub App JWT: %w", err)
	}
	if appJWT == "" {
		return repositoriesInstallationToken{}, qoderruntime.ErrGitHubAppNotCovered
	}
	installations, err := h.Queries.ListGitHubInstallationsByWorkspace(ctx, ws)
	if err != nil {
		return repositoriesInstallationToken{}, fmt.Errorf("list workspace GitHub installations: %w", err)
	}
	for _, installation := range installations {
		if !strings.EqualFold(installation.AccountLogin, owner) {
			continue
		}
		if beforeMint != nil {
			if err := beforeMint(); err != nil {
				return repositoriesInstallationToken{}, err
			}
		}
		h.githubQuotaClient().CountRepoGrant(installation.InstallationID)
		var grant repositoriesInstallationToken
		if isolatedPermissions != nil {
			grant, err = requestRepositoryInstallationGrant(ctx, appJWT, installation.InstallationID, owner, repos, isolatedPermissions)
		} else {
			grant, err = createRepositoriesInstallationToken(ctx, appJWT, installation.InstallationID, owner, repos, managedAgentTokenOptionalPermissions, readGrant)
		}
		if err == nil || grant.Token != "" {
			return grant, err
		}
		if errors.Is(err, errGitHubRepositoryNotCovered) {
			continue
		}
		if errors.Is(err, errGitHubAppPermissionsNotGranted) {
			return repositoriesInstallationToken{}, qoderruntime.ErrGitHubAppPermissions
		}
		return repositoriesInstallationToken{}, err
	}
	return repositoriesInstallationToken{}, qoderruntime.ErrGitHubAppNotCovered
}

// IssueDaemonGitHubRepoToken (POST /api/daemon/workspaces/{workspaceId}/github/repo-token)
// mints a short-lived GitHub App installation token scoped to one repository
// (or multiple repositories sharing the same GitHub App installation) for a
// daemon executing a task in a workspace with Managed Bot Git identity enabled.
func (h *Handler) IssueDaemonGitHubRepoToken(w http.ResponseWriter, r *http.Request) {
	h.handleDaemonGitHubRepoToken(w, r, "")
}

func (h *Handler) AdmitDaemonGitHubRepoRead(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "quotaBucket")
	switch bucket {
	case "core", "graphql", "mixed":
		h.handleDaemonGitHubRepoToken(w, r, bucket)
	default:
		writeError(w, http.StatusBadRequest, "unknown GitHub read quota bucket")
	}
}

func (h *Handler) handleDaemonGitHubRepoToken(w http.ResponseWriter, r *http.Request, bucket string) {
	workspaceID := strings.TrimSpace(chi.URLParam(r, "workspaceId"))
	audit := managedRepoTokenAudit{purpose: "unknown", result: "refused"}
	defer audit.log(r, workspaceID)
	var req daemonGitHubRepoTokenRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		audit.result = "invalid_request"
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	rawURLs := req.RepoURLs
	if len(rawURLs) == 0 && strings.TrimSpace(req.RepoURL) != "" {
		rawURLs = []string{req.RepoURL}
	}
	audit.taskID, _ = parseStrictUUID(req.TaskID)
	for _, raw := range rawURLs {
		if owner, repo, ok := parseGitHubOwnerRepo(raw); ok && validGitHubName(owner) && validGitHubName(repo) {
			audit.repositories = append(audit.repositories, owner+"/"+repo)
		}
	}
	isolated := req.Purpose == isolatedEgressPurpose
	var isolatedPermissions map[string]string
	if isolated {
		audit.purpose = isolatedEgressPurpose
		isolatedPermissions = isolatedEgressPermissions[req.Profile]
		if bucket != "" || isolatedPermissions == nil || !isCanonicalIsolatedEgressRepo(rawURLs) ||
			(req.RepoURL != "" && len(req.RepoURLs) > 0) {
			writeError(w, http.StatusBadRequest, "invalid isolated egress token request")
			return
		}
		switch middleware.DaemonAuthPathFromContext(r.Context()) {
		case middleware.DaemonAuthPathPAT, middleware.DaemonAuthPathDaemonToken:
		default:
			writeError(w, http.StatusForbidden, "isolated egress requires a daemon PAT or daemon token")
			return
		}
	} else if req.Profile != "" {
		writeError(w, http.StatusBadRequest, "unexpected token profile")
		return
	}
	if req.Purpose == "ci-watch" && bucket == "" {
		audit.purpose = "ci-watch"
		h.issueCIWatchToken(w, r, workspaceID, req, &audit)
		return
	}
	if req.Purpose != "" && !isolated {
		if bucket != "" || req.Purpose != "package-run" {
			writeError(w, http.StatusBadRequest, "unknown token purpose")
			return
		}
		audit.purpose = "package-run"
		if managedRepoTokenUser(r) == "" {
			writeError(w, http.StatusForbidden, "GitHub credentials require a resolved user")
			return
		}
		if !h.requireDaemonWorkspaceAccess(w, r, workspaceID) {
			return
		}
		if !h.daemonCredentialSeesWorkspaceConfig(r, workspaceID) {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		id, err := parseStrictUUID(workspaceID)
		if err != nil {
			writeError(w, http.StatusForbidden, "GitHub credentials are unavailable")
			return
		}
		ws, err := h.Queries.GetWorkspace(r.Context(), id)
		if err != nil || req.ReadGrant || githubReadGrantPolicy(ws.Settings).Enabled {
			writeError(w, http.StatusForbidden, "package credentials are unavailable")
			return
		}
		h.issuePackageRunToken(w, r, workspaceID, req, &audit)
		return
	}

	if !isolated {
		audit.purpose = "managed-bot"
	}
	ctx := r.Context()
	task, allowed := h.managedRepoTokenTask(r, workspaceID, req.TaskID)
	audit.runtimeID = task.RuntimeID
	if !allowed {
		message := "GitHub credentials require an authorized running task"
		if req.TaskID == "" {
			message = "GitHub credentials require a task ID. Update the Multica daemon."
		}
		writeError(w, http.StatusForbidden, message)
		return
	}
	ws, err := h.Queries.GetWorkspace(ctx, parseUUID(workspaceID))
	if err != nil {
		writeError(w, http.StatusForbidden, "GitHub credentials are unavailable")
		return
	}
	scope, allowed := h.managedRepoTokenScope(ctx, ws, task)
	if !allowed {
		writeError(w, http.StatusForbidden, "GitHub credentials require current run access")
		return
	}

	policy := githubReadGrantPolicy(ws.Settings)
	if policy.Enabled && (isolated || !policy.allows(req, task, scope.project, rawURLs)) || req.ReadGrant != policy.Enabled {
		writeError(w, http.StatusForbidden, "repository is outside the GitHub read grant")
		return
	}

	approved := parseWorkspaceRepos(ws.Repos)
	var commonOwner string
	multipleOwners := false
	seenRepos := make(map[string]struct{}, len(rawURLs))
	var repos []string
	for _, raw := range rawURLs {
		owner, repo, ok := parseGitHubOwnerRepo(raw)
		if !ok && len(rawURLs) == 1 {
			audit.result = "unmanaged"
			writeJSON(w, http.StatusOK, daemonGitHubRepoTokenResponse{Managed: false})
			return
		}
		if !ok || !managedRepoTokenAllows(scope.repos, owner, repo) || !managedRepoTokenAllows(approved, owner, repo) {
			writeError(w, http.StatusForbidden, "repository is outside the authorized run scope")
			return
		}
		if commonOwner == "" {
			commonOwner = owner
		} else if commonOwner != owner {
			multipleOwners = true
		}
		if _, dup := seenRepos[repo]; dup {
			continue
		}
		seenRepos[repo] = struct{}{}
		repos = append(repos, repo)
	}

	if multipleOwners || len(repos) == 0 || !githubFeaturesEnabled(ws) || workspaceAgentGitIdentityMode(ws.Settings) != AgentGitIdentityModeBot {
		if policy.Enabled {
			writeError(w, http.StatusForbidden, "GitHub read credentials are unavailable")
			return
		}
		if isolated {
			writeError(w, http.StatusForbidden, "managed GitHub credentials unavailable")
			return
		}
		if bucket != "" {
			writeError(w, http.StatusForbidden, "managed GitHub read unavailable")
			return
		}
		audit.result = "unmanaged"
		writeJSON(w, http.StatusOK, daemonGitHubRepoTokenResponse{Managed: false})
		return
	}

	if bucket != "" {
		audit.purpose = "managed-bot-read"
		audit.result = h.admitManagedGitHubRead(w, r, ws.ID, commonOwner, bucket)
		return
	}
	authorized := func(ctx context.Context) bool {
		current, allowed := h.managedRepoTokenTask(r, workspaceID, req.TaskID)
		currentWorkspace, workspaceErr := h.Queries.GetWorkspace(ctx, ws.ID)
		currentScope, hasScope := h.managedRepoTokenScope(ctx, currentWorkspace, current)
		currentPolicy := githubReadGrantPolicy(currentWorkspace.Settings)
		return allowed && workspaceErr == nil && hasScope && current.RuntimeID == task.RuntimeID &&
			current.AgentID == task.AgentID && currentPolicy.Enabled == policy.Enabled &&
			(!policy.Enabled || (currentPolicy.Revision == policy.Revision && currentPolicy.allows(req, current, currentScope.project, rawURLs))) &&
			currentScope.project == scope.project && slices.Equal(currentScope.people, scope.people) &&
			githubFeaturesEnabled(currentWorkspace) && workspaceAgentGitIdentityMode(currentWorkspace.Settings) == AgentGitIdentityModeBot &&
			managedRepoTokenAllowsAll(currentScope.repos, commonOwner, repos) &&
			managedRepoTokenAllowsAll(parseWorkspaceRepos(currentWorkspace.Repos), commonOwner, repos)
	}
	if req.Draft != nil {
		if isolated || policy.Enabled || len(repos) != 1 {
			writeError(w, http.StatusForbidden, "draft reservation requires an authorized managed write")
			return
		}
		h.reserveManagedDraft(w, r, ws, task, scope.project, commonOwner+"/"+repos[0], *req.Draft, authorized)
		return
	}
	caller, _ := parseStrictUUID(managedRepoTokenUser(r))
	var grantID pgtype.UUID
	var reserveErr error
	grant, err := h.issueWorkspaceRepositoriesToken(ctx, workspaceID, commonOwner, repos, policy.Enabled, isolatedPermissions, func() error {
		if !grantID.Valid {
			grantID, reserveErr = h.reserveManagedGitHubGrant(ctx, ws.ID, task, scope, caller)
		}
		return reserveErr
	})
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err != nil {
		if isolated && grant.Token != "" {
			audit.permissions = grant.Permissions
			h.refuseManagedGitHubGrant(saveCtx, ws.ID, grantID, grant)
			writeError(w, http.StatusBadGateway, "GitHub returned an invalid grant")
			return
		}
		if grantID.Valid {
			h.dropManagedGitHubGrant(saveCtx, grantID)
		}
		if reserveErr != nil {
			if errors.Is(reserveErr, pgx.ErrNoRows) {
				writeError(w, http.StatusForbidden, "run access changed while issuing GitHub credentials")
				return
			}
			slog.ErrorContext(ctx, "managed GitHub grant reservation failed", "task_id", task.ID, "error", reserveErr)
			writeError(w, http.StatusServiceUnavailable, "GitHub credential storage unavailable")
			return
		}
		if policy.Enabled {
			writeError(w, http.StatusBadGateway, "failed to mint GitHub read credentials")
			return
		}
		if isolated {
			writeError(w, http.StatusBadGateway, "failed to mint isolated egress credentials")
			return
		}
		if errors.Is(err, qoderruntime.ErrGitHubAppNotCovered) {
			audit.result = "unmanaged"
			writeJSON(w, http.StatusOK, daemonGitHubRepoTokenResponse{Managed: false})
			return
		}
		if errors.Is(err, qoderruntime.ErrGitHubAppPermissions) {
			writeJSON(w, http.StatusOK, daemonGitHubRepoTokenResponse{Managed: false, PermissionsMissing: true})
			return
		}
		slog.WarnContext(r.Context(), "daemon github repo token failed", "workspace_id", workspaceID, "owner", commonOwner, "repos", repos, "error", err)
		writeError(w, http.StatusBadGateway, "failed to mint GitHub repository token")
		return
	}
	audit.permissions = grant.Permissions
	validPermissions := managedRepoTokenPermissionsValid(grant.Permissions)
	if policy.Enabled {
		validPermissions = maps.Equal(grant.Permissions, githubReadPermissions)
	} else if isolated {
		validPermissions = maps.Equal(grant.Permissions, isolatedPermissions)
	}
	if !grant.ExpiresAt.After(time.Now()) || !validPermissions {
		h.refuseManagedGitHubGrant(saveCtx, ws.ID, grantID, grant)
		writeError(w, http.StatusBadGateway, "GitHub returned an invalid grant")
		return
	}
	pending, err := h.sealManagedGitHubGrant(saveCtx, grantID, ws.ID, grant)
	if err != nil {
		slog.ErrorContext(saveCtx, "managed GitHub grant persistence failed", "grant_id", grantID, "error", err)
		h.refuseManagedGitHubGrant(saveCtx, ws.ID, grantID, grant)
		writeError(w, http.StatusServiceUnavailable, "GitHub credential storage unavailable")
		return
	}
	if pending || !authorized(ctx) {
		h.refuseManagedGitHubGrant(saveCtx, ws.ID, grantID, grant)
		writeError(w, http.StatusForbidden, "run access changed while issuing GitHub credentials")
		return
	}

	audit.result = "issued"
	w.Header().Set("Cache-Control", "no-store")
	botLogin, botEmail := githubBotIdentity(r.Context())
	resp := daemonGitHubRepoTokenResponse{
		Managed:  true,
		Token:    grant.Token,
		BotLogin: botLogin,
		BotEmail: botEmail,
		Owner:    commonOwner,
	}
	resp.ReadGrant = policy.Enabled
	if len(repos) == 1 {
		resp.Repo = repos[0]
	}
	writeJSON(w, http.StatusOK, resp)
}

func managedRepoTokenPermissionsValid(granted map[string]string) bool {
	for name, want := range repositoryTokenPermissions {
		if granted[name] != want {
			return false
		}
	}
	for name, value := range granted {
		if ceiling, core := repositoryTokenPermissions[name]; core && value == ceiling {
			continue
		}
		if githubPermissionRank(value) > githubPermissionRank(managedAgentTokenOptionalPermissions[name]) {
			return false
		}
	}
	return true
}
