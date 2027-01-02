// Package ghsnapshot fetches a GitHub pull request's CI + mergeability state
// from the GitHub API and treats that response as the single source of truth
// for the PR card (MUL-5265, Plan C). Webhooks and page visits only trigger a
// refresh; nothing here infers state incrementally from webhook payloads.
//
// The package has three layers:
//   - Client (this file): GitHub App auth — App JWT → installation access
//     token (cached per installation, refreshed early) → REST calls.
//   - snapshot.go: PR / Checks / Statuses queries, pagination, and
//     normalization into a flat per-check snapshot.
//   - refresh.go: the outbound work queue (dedup, single in-flight per PR,
//     bounded concurrency, Retry-After backoff), the head-SHA-guarded atomic
//     write, and the trigger surfaces (webhook / page visit / TTL sweep).
//
// Credential hygiene (acceptance criterion 6): the App private key and every
// installation token are treated as opaque secrets and are NEVER written to a
// log or embedded in an error message.
package ghsnapshot

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/sync/singleflight"
)

const (
	defaultAPIBase = "https://api.github.com"
	// Renew an installation token this long before it actually expires so an
	// in-flight request never races the expiry boundary. GitHub tokens live
	// one hour.
	tokenRenewSkew = 5 * time.Minute
)

// RateLimitError signals that GitHub asked us to back off. RetryAfter is how
// long to wait before retrying; it is derived from the Retry-After header, or
// the X-RateLimit-Reset header, or a conservative default.
type RateLimitError struct {
	RetryAfter time.Duration
	Shed       bool // The read was refused locally.
}

func (e *RateLimitError) Error() string {
	if e.Shed {
		return fmt.Sprintf("github read deferred to reserve write quota, retry after %s", e.RetryAfter)
	}
	return fmt.Sprintf("github rate limited, retry after %s", e.RetryAfter)
}

// Client is an installation-token-authenticated GitHub API client. A nil
// *Client is a valid "feature disabled" value — every method the refresh
// pipeline calls tolerates it — so a deployment without a GitHub App private
// key degrades cleanly (acceptance criterion 4).
type Client struct {
	appID      string
	privateKey *rsa.PrivateKey
	apiBase    string
	httpClient *http.Client
	now        func() time.Time

	mu     sync.Mutex
	tokens map[int64]cachedToken
	// sf collapses concurrent token mints for the same installation into a
	// single HTTP call, so the N workers of one installation don't each mint a
	// token on a cold cache or a simultaneous renew.
	sf singleflight.Group

	floorOverride *int
	rates         map[int64]rateWindow // Guarded by mu.
	graphqlRates  map[int64]rateWindow
	probeFlight   singleflight.Group
	callers       map[int64]map[string]CallerStat
	quotaProbes   map[int64]time.Time
	reads         readCache
}

type cachedToken struct {
	token  string
	expiry time.Time
	// permissions is what GitHub granted this token, e.g. {"checks": "read"}.
	permissions map[string]string
}

// NewClientFromEnv builds a Client from GITHUB_APP_ID and GITHUB_APP_PRIVATE_KEY.
//
//   - Both unset → (nil, nil): the App API is simply not configured for this
//     deployment; the caller degrades the whole feature off.
//   - Key present but malformed → (nil, err): operator-actionable, surface it.
func NewClientFromEnv() (*Client, error) {
	appID := strings.TrimSpace(os.Getenv("GITHUB_APP_ID"))
	pemKey := strings.TrimSpace(os.Getenv("GITHUB_APP_PRIVATE_KEY"))
	if appID == "" || pemKey == "" {
		return nil, nil
	}
	key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(pemKey))
	if err != nil {
		// Deliberately do not include the key material in the error.
		return nil, fmt.Errorf("parse GITHUB_APP_PRIVATE_KEY: %w", err)
	}
	return NewClient(appID, key, defaultAPIBase, &http.Client{Timeout: 20 * time.Second}), nil
}

// NewClient builds a Client for the GitHub App appID, signing with key and
// calling the REST API rooted at apiBase through httpClient.
func NewClient(appID string, key *rsa.PrivateKey, apiBase string, httpClient *http.Client) *Client {
	return &Client{
		appID:         appID,
		privateKey:    key,
		apiBase:       apiBase,
		httpClient:    httpClient,
		now:           time.Now,
		tokens:        map[int64]cachedToken{},
		floorOverride: floorFromEnv(),
	}
}

// Enabled reports whether the App API is configured. A nil client is disabled.
func (c *Client) Enabled() bool { return c != nil && c.privateKey != nil }

// signAppJWT mints the short-lived RS256 JWT GitHub requires for
// App-authenticated calls. iat is back-dated 60s to absorb clock skew and exp
// is capped at 9 minutes (GitHub's ceiling is 10).
func (c *Client) signAppJWT(now time.Time) (string, error) {
	claims := jwt.MapClaims{
		"iat": now.Add(-60 * time.Second).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": c.appID,
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	signed, err := tok.SignedString(c.privateKey)
	if err != nil {
		return "", errors.New("sign App JWT failed")
	}
	return signed, nil
}

// installationToken returns a cached installation access token, minting a new
// one via POST /app/installations/{id}/access_tokens when the cache is empty or
// within the renew skew of expiry. Concurrent callers for the same installation
// are collapsed by singleflight, so a cold cache under N workers mints once.
func (c *Client) installationToken(ctx context.Context, installationID int64) (string, error) {
	grant, err := c.installationGrant(ctx, installationID)
	if err != nil {
		return "", err
	}
	return grant.token, nil
}

// installationGrant is installationToken returning the token together with
// the permissions GitHub granted it.
func (c *Client) installationGrant(ctx context.Context, installationID int64) (cachedToken, error) {
	if grant, ok := c.cachedGrant(installationID); ok {
		return grant, nil
	}
	v, err, _ := c.sf.Do(strconv.FormatInt(installationID, 10), func() (any, error) {
		// A concurrent caller may have minted while we waited for the flight.
		if grant, ok := c.cachedGrant(installationID); ok {
			return grant, nil
		}
		return c.mintInstallationToken(ctx, installationID)
	})
	if err != nil {
		return cachedToken{}, err
	}
	return v.(cachedToken), nil
}

// cachedToken returns a cached token that is still outside the renew skew.
func (c *Client) cachedToken(installationID int64) (string, bool) {
	grant, ok := c.cachedGrant(installationID)
	return grant.token, ok
}

// cachedGrant returns the cached token and its permissions while the token is
// still outside the renew skew.
func (c *Client) cachedGrant(installationID int64) (cachedToken, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.tokens[installationID]; ok && now.Add(tokenRenewSkew).Before(t.expiry) {
		return t, true
	}
	return cachedToken{}, false
}

// mintInstallationToken exchanges the App JWT for a fresh installation token and
// caches it. Called under singleflight, so only one runs per installation.
func (c *Client) mintInstallationToken(ctx context.Context, installationID int64) (cachedToken, error) {
	now := c.now()
	appJWT, err := c.signAppJWT(now)
	if err != nil {
		return cachedToken{}, err
	}
	endpoint := fmt.Sprintf("%s/app/installations/%d/access_tokens", strings.TrimRight(c.apiBase, "/"), installationID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return cachedToken{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+appJWT)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return cachedToken{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if isRateLimited(resp, body) {
		return cachedToken{}, rateLimitFromResponse(resp, c.now())
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		// Never echo the body — a token-mint failure body can contain sensitive
		// hints; the status code is enough to diagnose.
		return cachedToken{}, fmt.Errorf("github installation token: unexpected status %d", resp.StatusCode)
	}
	var parsed struct {
		Token       string            `json:"token"`
		ExpiresAt   string            `json:"expires_at"`
		Permissions map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return cachedToken{}, errors.New("github installation token: malformed response")
	}
	if parsed.Token == "" {
		return cachedToken{}, errors.New("github installation token: empty token")
	}
	expiry := now.Add(time.Hour)
	if parsed.ExpiresAt != "" {
		if t, err := time.Parse(time.RFC3339, parsed.ExpiresAt); err == nil {
			expiry = t
		}
	}
	grant := cachedToken{token: parsed.Token, expiry: expiry, permissions: parsed.Permissions}
	c.mu.Lock()
	c.tokens[installationID] = grant
	c.mu.Unlock()
	return grant, nil
}

// tokenCanRead reports whether the installation's cached token was granted at
// least read access to permission. It answers false until a request on this
// installation has minted a token, so callers ask after their first request.
func (c *Client) tokenCanRead(installationID int64, permission string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return grantsRead(c.tokens[installationID].permissions, permission)
}

// installationCanRead reports whether the installation's current token was
// granted at least read access to permission. A 401 elsewhere on the
// installation can empty the cache mid-snapshot; that is not a missing
// permission, so the answer comes from the shared token path, which waits for
// the replacement. A failed renewal is returned rather than read as "no".
func (c *Client) installationCanRead(ctx context.Context, installationID int64, permission string) (bool, error) {
	grant, err := c.installationGrant(ctx, installationID)
	if err != nil {
		return false, err
	}
	return grantsRead(grant.permissions, permission), nil
}

func grantsRead(permissions map[string]string, permission string) bool {
	switch permissions[permission] {
	case "read", "write", "admin":
		return true
	}
	return false
}

// restGet authenticates against a fixed API path. Response bodies and tokens
// never appear in errors; permission failures must not pause an installation.
func (c *Client) restGet(ctx context.Context, installationID int64, path string) (json.RawMessage, error) {
	return c.sharedRead(ctx, installationID, path)
}

func (c *Client) restDo(ctx context.Context, installationID int64, method, path string, payload []byte, cached cachedRead) (cachedRead, error) {
	endpoint := strings.TrimRight(c.apiBase, "/") + path
	token, canRetry := c.cachedToken(installationID)
	var resp *http.Response
	for {
		if !canRetry {
			var err error
			token, err = c.installationToken(ctx, installationID)
			if err != nil {
				return cachedRead{}, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
		if err != nil {
			return cachedRead{}, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("Authorization", "Bearer "+token)
		if len(payload) != 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		if cached.etag != "" {
			req.Header.Set("If-None-Match", cached.etag)
		}
		resp, err = c.httpClient.Do(req)
		if err != nil {
			return cachedRead{}, err
		}
		c.observeRate(installationID, path == "/graphql", resp.Header)
		if path != "/rate_limit" {
			if resp.StatusCode == http.StatusNotModified && cached.etag != "" {
				c.countCaller(installationID, method, path, CallerStat{NotModified: 1})
			} else {
				c.countCaller(installationID, method, path, CallerStat{Network: 1})
			}
		}
		if resp.StatusCode != http.StatusUnauthorized {
			break
		}
		resp.Body.Close()
		// A delayed rejection must not evict another caller's replacement.
		c.mu.Lock()
		if c.tokens[installationID].token == token {
			delete(c.tokens, installationID)
		}
		c.mu.Unlock()
		if !canRetry {
			return cachedRead{}, fmt.Errorf("github REST: unexpected status %d", resp.StatusCode)
		}
		if err := ctx.Err(); err != nil {
			return cachedRead{}, err
		}
		canRetry = false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && cached.etag != "" {
		cached.validated = c.now()
		return cached, nil
	}
	const maxBody = 8 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return cachedRead{}, errors.New("github REST: failed to read response")
	}
	if isRateLimited(resp, body) {
		return cachedRead{}, rateLimitFromResponse(resp, c.now())
	}
	if resp.StatusCode != http.StatusOK && (method == http.MethodGet || resp.StatusCode != http.StatusCreated) {
		return cachedRead{}, fmt.Errorf("github REST: unexpected status %d", resp.StatusCode)
	}
	if len(body) > maxBody {
		return cachedRead{}, errors.New("github REST: response exceeds size limit")
	}
	return cachedRead{body: body, etag: resp.Header.Get("ETag"), validated: c.now()}, nil
}

// ErrStatusesNotWritable means no commit status was sent because statuses:write is not granted.
var ErrStatusesNotWritable = errors.New("github: installation lacks statuses:write")

// GetFreshJSON makes an independent REST request for a decision that needs
// current GitHub state, such as evaluating the agent-review merge gate.
func (c *Client) GetFreshJSON(ctx context.Context, installationID int64, path string, v any) error {
	result, err := c.restDo(ctx, installationID, http.MethodGet, path, nil, cachedRead{})
	if err != nil {
		return err
	}
	return json.Unmarshal(result.body, v)
}

// GetActionsJobLog reads one job's bounded log using the installation's existing Actions access.
func (c *Client) GetActionsJobLog(ctx context.Context, installationID int64, repository string, jobID int64) ([]byte, error) {
	path := fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", repository, jobID)
	result, err := c.restDo(ctx, installationID, http.MethodGet, path, nil, cachedRead{})
	return result.body, err
}

// PostCommitStatus sets one commit status at path, only with a statuses:write grant.
func (c *Client) PostCommitStatus(ctx context.Context, installationID int64, path, state, statusContext, description, targetURL string) error {
	grant, err := c.installationGrant(ctx, installationID)
	if err != nil {
		return err
	}
	if granted := grant.permissions["statuses"]; granted != "write" && granted != "admin" {
		return ErrStatusesNotWritable
	}
	body, _ := json.Marshal(map[string]string{"state": state, "context": statusContext, "description": description, "target_url": targetURL})
	_, err = c.restDo(ctx, installationID, http.MethodPost, path, body, cachedRead{})
	return err
}

func isRateLimited(resp *http.Response, body []byte) bool {
	if resp.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if resp.StatusCode != http.StatusForbidden {
		return false
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "" {
		return true
	}
	var failure struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &failure) != nil {
		return false
	}
	message := strings.ToLower(failure.Message)
	return strings.Contains(message, "secondary rate limit") || strings.Contains(message, "abuse detection")
}

// rateLimitFromResponse builds a RateLimitError from GitHub's throttling
// headers. Retry-After (seconds) wins; then X-RateLimit-Reset (unix seconds);
// otherwise a conservative 60s. The wait is clamped to [1s, 5m].
func rateLimitFromResponse(resp *http.Response, now time.Time) *RateLimitError {
	wait := time.Minute
	if v := resp.Header.Get("Retry-After"); v != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && secs >= 0 {
			wait = time.Duration(secs) * time.Second
		}
	} else if v := resp.Header.Get("X-RateLimit-Reset"); v != "" {
		if unix, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			if d := time.Unix(unix, 0).Sub(now); d > 0 {
				wait = d
			}
		}
	}
	if wait < time.Second {
		wait = time.Second
	}
	if wait > 5*time.Minute {
		wait = 5 * time.Minute
	}
	return &RateLimitError{RetryAfter: wait}
}

// MergedInto reports a merged pull request's merge commit and whether the
// deployed commit contains it: GitHub's compare from the merge commit to the
// deployed one is ahead or identical exactly when the merge is an ancestor
// (RC-308).
func (c *Client) MergedInto(ctx context.Context, installationID int64, owner, repo string, number int32, deployedSHA string) (string, bool, error) {
	base := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	raw, err := c.restGet(ctx, installationID, fmt.Sprintf("%s/pulls/%d", base, number))
	if err != nil {
		return "", false, err
	}
	var pr struct {
		Merged         bool   `json:"merged"`
		MergeCommitSHA string `json:"merge_commit_sha"`
	}
	if err = json.Unmarshal(raw, &pr); err != nil {
		return "", false, errors.New("github REST: unreadable pull request")
	}
	if !pr.Merged || pr.MergeCommitSHA == "" {
		return "", false, nil
	}
	raw, err = c.restGet(ctx, installationID, base+"/compare/"+url.PathEscape(pr.MergeCommitSHA)+"..."+url.PathEscape(deployedSHA))
	if err != nil {
		return pr.MergeCommitSHA, false, err
	}
	var cmp struct {
		Status string `json:"status"`
	}
	if err = json.Unmarshal(raw, &cmp); err != nil {
		return pr.MergeCommitSHA, false, errors.New("github REST: unreadable compare")
	}
	return pr.MergeCommitSHA, cmp.Status == "ahead" || cmp.Status == "identical", nil
}
