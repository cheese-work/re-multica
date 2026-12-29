package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/entitlement"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/service"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
)

func middlewareName(mw func(http.Handler) http.Handler) string {
	return runtime.FuncForPC(reflect.ValueOf(mw).Pointer()).Name()
}

// TestAPIRateLimitCoversRESTRoutes holds that every route behind the regular
// Auth middleware passes the API rate limiter (MUL-11336), so a route added
// to the REST group or the plugin bridge is limited without extra
// configuration.
func TestAPIRateLimitCoversRESTRoutes(t *testing.T) {
	router := NewRouter(nil, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil)

	checked := 0
	err := chi.Walk(router.(chi.Routes), func(method, route string, _ http.Handler, mws ...func(http.Handler) http.Handler) error {
		var authAt, limitAt, failuresAt = -1, -1, -1
		for i, mw := range mws {
			name := middlewareName(mw)
			switch {
			// Inlining changes the package prefix and numeric closure suffix.
			// Match the Auth function boundary instead of a compiler-specific name.
			case strings.Contains(name, ".Auth."):
				authAt = i
			case strings.HasSuffix(name, "(*APIRateLimiter).Middleware-fm"):
				limitAt = i
			case strings.HasSuffix(name, "(*APIRateLimiter).AuthFailures-fm"):
				failuresAt = i
			}
		}
		if authAt < 0 {
			return nil
		}
		checked++
		if limitAt != authAt+1 || failuresAt != authAt-1 {
			t.Errorf("%s %s: Auth at %d, AuthFailures at %d, rate limit at %d; want the limiter around Auth", method, route, authAt, failuresAt, limitAt)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if checked < 200 {
		t.Fatalf("checked %d routes behind Auth, want the whole REST group", checked)
	}
}

func TestAPIRateLimitConfigFromEnvDefaultsAndOverrides(t *testing.T) {
	t.Setenv("RATE_LIMIT_API_ACTION", "")
	t.Setenv("RATE_LIMIT_API_PAT_UNIT_BYTES", "")
	t.Setenv("RATE_LIMIT_API_PAT_HEAVY_COMMENTS_ACTION", "")
	t.Setenv("RATE_LIMIT_API_PAT_HEAVY_COMMENTS_PER_HOUR", "")
	t.Setenv("RATE_LIMIT_API_PAT_HEAVY_COMMENTS_BURST", "")

	cfg := apiRateLimitConfigFromEnv(nil)
	if cfg.Action != entitlement.ActionEnforce {
		t.Fatalf("default Action = %q, want enforce", cfg.Action)
	}
	if cfg.PATUnitBytes != middleware.DefaultPATUnitBytes {
		t.Fatalf("default PATUnitBytes = %d, want %d", cfg.PATUnitBytes, middleware.DefaultPATUnitBytes)
	}
	if cfg.PATHeavyCommentsBurst != middleware.DefaultPATHeavyCommentsBurst {
		t.Fatalf("default PATHeavyCommentsBurst = %d, want %d", cfg.PATHeavyCommentsBurst, middleware.DefaultPATHeavyCommentsBurst)
	}
	if cfg.PATHeavyCommentsAction != "" {
		t.Fatalf("default PATHeavyCommentsAction = %q, want empty (inherits Action)", cfg.PATHeavyCommentsAction)
	}

	t.Setenv("RATE_LIMIT_API_PAT_UNIT_BYTES", "0")
	t.Setenv("RATE_LIMIT_API_PAT_HEAVY_COMMENTS_ACTION", "observe")
	t.Setenv("RATE_LIMIT_API_PAT_HEAVY_COMMENTS_PER_HOUR", "45")
	t.Setenv("RATE_LIMIT_API_PAT_HEAVY_COMMENTS_BURST", "8")

	overridden := apiRateLimitConfigFromEnv(nil)
	if overridden.PATUnitBytes != 0 {
		t.Fatalf("overridden PATUnitBytes = %d, want 0", overridden.PATUnitBytes)
	}
	if overridden.PATHeavyCommentsAction != entitlement.ActionObserve {
		t.Fatalf("overridden PATHeavyCommentsAction = %q, want observe", overridden.PATHeavyCommentsAction)
	}
	if overridden.PATHeavyCommentsPerHour != 45 || overridden.PATHeavyCommentsBurst != 8 {
		t.Fatalf("overridden heavy comments = (%d, %d), want (45, 8)",
			overridden.PATHeavyCommentsPerHour, overridden.PATHeavyCommentsBurst)
	}

	// Docker Compose passes unset env vars as empty strings (""): when PAT rate
	// limiting is active (self-hosted PATPerHour > 0 or Cloud connected), empty
	// string must still enable the 30/hour default, whereas explicit "0" disables it.
	t.Setenv("RATE_LIMIT_API_ACTION", "enforce")
	t.Setenv("RATE_LIMIT_API_PAT_PER_HOUR", "2500")
	t.Setenv("RATE_LIMIT_API_PAT_HEAVY_COMMENTS_PER_HOUR", "")
	t.Setenv("RATE_LIMIT_API_PAT_HEAVY_COMMENTS_ACTION", "")
	composeCfg := effectiveAPIRateLimitConfig(apiRateLimitConfigFromEnv(nil), false)
	if composeCfg.PATHeavyCommentsPerHour != middleware.DefaultPATHeavyCommentsPerHour {
		t.Fatalf("empty env with PATPerHour>0: PATHeavyCommentsPerHour = %d, want %d",
			composeCfg.PATHeavyCommentsPerHour, middleware.DefaultPATHeavyCommentsPerHour)
	}

	t.Setenv("RATE_LIMIT_API_PAT_PER_HOUR", "0")
	cloudCfg := effectiveAPIRateLimitConfig(apiRateLimitConfigFromEnv(nil), true)
	if cloudCfg.PATHeavyCommentsPerHour != middleware.DefaultPATHeavyCommentsPerHour {
		t.Fatalf("empty env with Cloud enabled: PATHeavyCommentsPerHour = %d, want %d",
			cloudCfg.PATHeavyCommentsPerHour, middleware.DefaultPATHeavyCommentsPerHour)
	}

	t.Setenv("RATE_LIMIT_API_PAT_HEAVY_COMMENTS_PER_HOUR", "0")
	disabledCfg := effectiveAPIRateLimitConfig(apiRateLimitConfigFromEnv(nil), true)
	if disabledCfg.PATHeavyCommentsPerHour != 0 {
		t.Fatalf("explicit 0 env: PATHeavyCommentsPerHour = %d, want 0", disabledCfg.PATHeavyCommentsPerHour)
	}
}

func TestAPIRateLimitDedicatedRedisObserve(t *testing.T) {
	redisURL := os.Getenv("REDIS_TEST_URL")
	if redisURL == "" {
		t.Skip("REDIS_TEST_URL not set")
	}
	t.Setenv("REDIS_URL", "")
	t.Setenv("RATE_LIMIT_API_REDIS_URL", redisURL)
	t.Setenv("RATE_LIMIT_API_ACTION", "observe")
	t.Setenv("RATE_LIMIT_API_SESSION_PER_HOUR", "1")
	t.Setenv("RATE_LIMIT_PUBLIC_MCP", "1")

	limiter := newAPIRateLimitRedisClient(nil)
	if limiter != nil {
		t.Cleanup(func() { _ = limiter.Close() })
	}
	businessMetrics := metrics.NewBusinessMetrics()
	registry := prometheus.NewRegistry()
	registry.MustRegister(businessMetrics.Collectors()...)

	email := service.NewEmailService()
	email.SetVerificationCodeSender(func(string, string) error { return nil })
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil,
		RouterOptions{APIRateLimitRedis: limiter, BusinessMetrics: businessMetrics, EmailService: email})

	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	emailAddress := "rest-redis-" + uuid.NewString() + "@example.test"
	userID := f.User(t, "REST Redis fixture", emailAddress)
	sessionToken, err := generateTestJWT(userID, emailAddress, "REST Redis fixture")
	if err != nil {
		t.Fatal(err)
	}

	checkREST := func(wantLimit string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
		req.Header.Set("Authorization", "Bearer "+sessionToken)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("X-RateLimit-Requests-Limit") != wantLimit {
			t.Fatalf("GET /api/me: status = %d, limit header = %q; want 200 and limit %q",
				rec.Code, rec.Header().Get("X-RateLimit-Requests-Limit"), wantLimit)
		}
	}
	checkREST("1")
	checkREST("1")
	const metric = "multica_api_rate_limit_decision_total"
	const want = `# HELP multica_api_rate_limit_decision_total Total API rate limit decisions by caller class and decision.
# TYPE multica_api_rate_limit_decision_total counter
multica_api_rate_limit_decision_total{kind="session",result="allow"} 1
multica_api_rate_limit_decision_total{kind="session",result="would_reject"} 1
`
	if err := testutil.GatherAndCompare(registry, strings.NewReader(want), metric); err != nil {
		t.Fatal(err)
	}

	mcpToken := mintScopedPATDirect(t, testUserID, []string{auth.PATScopeMCPRead}, testWorkspaceID)
	for range 2 {
		req := httptest.NewRequest(http.MethodPost, "/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		req.Header.Set("Authorization", "Bearer "+mcpToken)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"result"`) {
			t.Fatalf("MCP ping: status = %d, body = %s; want a successful reply", rec.Code, rec.Body)
		}
	}

	if err := limiter.Close(); err != nil {
		t.Fatal(err)
	}
	checkREST("")

	t.Cleanup(func() {
		if _, err := testPool.Exec(context.Background(), `DELETE FROM verification_code WHERE email = $1`, emailAddress); err != nil {
			t.Errorf("cleanup verification code: %v", err)
		}
	})
	req := httptest.NewRequest(http.MethodPost, "/auth/send-code",
		strings.NewReader(`{"email":"`+emailAddress+`"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /auth/send-code: status = %d, want 200: %s", rec.Code, rec.Body)
	}
}

func TestAPIRateLimitRedisSelection(t *testing.T) {
	shared := &redis.UniversalOptions{Addrs: []string{"shared.example.test:6379"}, DB: 1}
	for _, tc := range []struct {
		name, url, addr string
		shared          *redis.UniversalOptions
		db              int
	}{
		{name: "unconfigured"},
		{name: "shared only", url: " ", shared: shared, addr: "shared.example.test:6379", db: 1},
		{name: "dedicated override", url: " redis://rest.example.test:6380/2 ", shared: shared, addr: "rest.example.test:6380", db: 2},
		{name: "invalid override", url: "invalid", shared: shared, addr: "shared.example.test:6379", db: 1},
		{name: "invalid override without shared Redis", url: "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RATE_LIMIT_API_REDIS_URL", tc.url)
			client := newAPIRateLimitRedisClient(tc.shared)
			if client != nil {
				t.Cleanup(func() { _ = client.Close() })
			}
			if tc.addr == "" {
				if client != nil {
					t.Fatal("expected no REST Redis client")
				}
				return
			}
			standalone, ok := client.(*redis.Client)
			if !ok {
				t.Fatalf("REST Redis client = %T, want *redis.Client", client)
			}
			opts := standalone.Options()
			if opts.Addr != tc.addr || opts.DB != tc.db || !opts.ContextTimeoutEnabled {
				t.Fatalf("REST Redis client = %s/%d, context deadlines = %t; want %s/%d and context deadlines",
					opts.Addr, opts.DB, opts.ContextTimeoutEnabled, tc.addr, tc.db)
			}
		})
	}
}
