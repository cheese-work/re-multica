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
	"time"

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

// Every authenticated GET inherits the read class. Reads using another method
// (such as export and query POSTs) must opt in at their route registration.
func TestBulkReadRoutesHaveLimitClass(t *testing.T) {
	router, h := NewRouterWithOptions(nil, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{})
	for _, entry := range []struct {
		name   string
		router chi.Router
	}{
		{"REST", router},
		{"MCP backend", newPublicMCPBackendRouter(h, h.Queries, nil)},
	} {
		t.Run(entry.name, func(t *testing.T) {
			err := chi.Walk(entry.router, func(method, route string, handler http.Handler, mws ...func(http.Handler) http.Handler) error {
				var auth, read, bulk bool
				for _, mw := range mws {
					name := middlewareName(mw)
					auth = auth || strings.Contains(name, ".Auth.")
					read = read || strings.HasSuffix(name, "(*ReadVolumeMonitor).Reads-fm")
					bulk = bulk || strings.HasSuffix(name, "(*ReadVolumeMonitor).BulkRead-fm")
				}
				if entry.name == "REST" && !auth {
					return nil
				}
				if method == http.MethodGet {
					if !read {
						t.Errorf("%s %s has no read limit class", method, route)
					}
					return nil
				}
				if endpoint, ok := handler.(http.HandlerFunc); ok && !bulk {
					name := runtime.FuncForPC(reflect.ValueOf(endpoint).Pointer()).Name()
					name = name[strings.LastIndex(name, ".")+1:]
					for _, prefix := range []string{"Get", "List", "Search", "Query", "Export", "Snapshot"} {
						if strings.HasPrefix(name, prefix) {
							t.Errorf("%s %s (%s) has no bulk-read limit class", method, route, name)
						}
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReadVolumeCoversPublicRoutes(t *testing.T) {
	redisURL := os.Getenv("REDIS_TEST_URL")
	if redisURL == "" {
		t.Skip("REDIS_TEST_URL not set")
	}
	t.Setenv("REDIS_URL", "")
	t.Setenv("RATE_LIMIT_API_REDIS_URL", redisURL)
	t.Setenv("RATE_LIMIT_API_ACTION", "observe")
	rateRedis := newAPIRateLimitRedisClient(nil)
	if rateRedis == nil {
		t.Fatal("could not configure the test Redis connection")
	}
	t.Cleanup(func() { _ = rateRedis.Close() })

	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	f.UserID = f.User(t, "Read-volume test account", "read-volume-"+uuid.NewString()+"@example.test")
	slug := "read-volume-" + uuid.NewString()[:8]
	f.WorkspaceID = f.Workspace(t, "Read volume", slug)
	f.Cleanup(t, `DELETE FROM inbox_item WHERE workspace_id = $1`, f.WorkspaceID)
	f.Member(t, f.WorkspaceID, f.UserID, "owner")
	f.Issue(t, "Read-volume fixture")
	leader := f.Agent(t, "Export test leader", "")
	squad := f.Squad(t, "Read-volume fixture", leader)
	f.SquadMember(t, squad, "agent", leader)
	session, err := generateTestJWT(f.UserID, "", "Read-volume test account")
	if err != nil {
		t.Fatal(err)
	}
	mcpToken := mintScopedPATDirect(t, f.UserID, []string{auth.PATScopeMCPRead}, f.WorkspaceID)
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil,
		RouterOptions{APIRateLimitRedis: rateRedis})

	key := "mul:api:read-volume:" + f.UserID
	t.Cleanup(func() { _ = rateRedis.Del(context.Background(), key).Err() })
	for _, route := range []struct {
		name, method, path, token, body string
	}{
		{"REST list", http.MethodGet, "/api/issues", session, ""},
		{"Search snapshot", http.MethodGet, "/api/search-index/snapshot", session, ""},
		{"Squad export", http.MethodPost, "/api/squads/" + squad + "/export", session, "{}"},
		{"MCP read", http.MethodPost, "/w/" + slug + "/mcp", mcpToken,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_issues","arguments":{}}}`},
	} {
		t.Run(route.name, func(t *testing.T) {
			if err := rateRedis.Del(t.Context(), key).Err(); err != nil {
				t.Fatal(err)
			}
			read := func() {
				t.Helper()
				req := httptest.NewRequest(route.method, route.path, strings.NewReader(route.body))
				req.Header.Set("Authorization", "Bearer "+route.token)
				req.Header.Set("X-Workspace-ID", f.WorkspaceID)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s returned %d: %s", route.name, rec.Code, rec.Body)
				}
			}
			countAlerts := func() int {
				return f.Count(t, `SELECT count(*) FROM inbox_item WHERE workspace_id = $1 AND type = 'read_volume_alert'`, f.WorkspaceID)
			}
			before := countAlerts()
			read()
			readBytes, err := rateRedis.HGet(t.Context(), key, "bytes").Int()
			if err != nil || readBytes <= 0 {
				t.Fatalf("%s did not record read bytes: %d, %v", route.name, readBytes, err)
			}
			if got, err := rateRedis.HGet(t.Context(), key, "alerted").Int(); err != nil || got != 0 {
				t.Fatalf("%s ordinary read: alerted = %d, %v", route.name, got, err)
			}
			if got := countAlerts(); got != before {
				t.Fatalf("%s ordinary read delivered %d alerts", route.name, got-before)
			}
			// MCP resolves workspace access with an unscoped read before the
			// tool read. Leave room for both so the tool itself trips the alert.
			if err := rateRedis.HSet(t.Context(), key, "slot", time.Now().Unix()/300+1, "bytes", (200<<20)-readBytes).Err(); err != nil {
				t.Fatal(err)
			}
			read()
			deadline := time.Now().Add(5 * time.Second)
			got := countAlerts()
			for got == before && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
				got = countAlerts()
			}
			if got != before+1 {
				t.Fatalf("%s burst delivered %d alerts, want one", route.name, got-before)
			}
		})
	}
}
