package daemon

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/controlauth"
)

func TestDaemonRouteAccess(t *testing.T) {
	cfg := Config{WorkspacesRoot: t.TempDir()}
	d := New(cfg, slog.Default())
	d.registerActiveRepoCheckoutTask("fixture-task", activeRepoCheckoutTask{TaskID: "task", IssueID: "issue"})
	calls := make(chan struct{}, 1)
	d.cancelFunc = func() { calls <- struct{}{} }

	dir := t.TempDir()
	token, err := controlauth.Write(dir, "19514")
	if err != nil {
		t.Fatal(err)
	}
	mux := d.healthMux(time.Now(), token)
	rules := map[string]struct {
		method string
		access daemonRouteAccess
	}{
		"/health":                      {http.MethodGet, publicAccess},
		"/shutdown":                    {http.MethodPost, controlAccess},
		"/drain":                       {http.MethodPost, controlAccess},
		"/update-drain":                {http.MethodPost, controlAccess},
		"/gc":                          {http.MethodPost, controlAccess},
		"/config/max-concurrent-tasks": {http.MethodPost, controlAccess},
		"/disk-usage":                  {http.MethodGet, controlAccess},
		"/storage/clean":               {http.MethodPost, controlAccess},
		"/repo/checkout":               {http.MethodPost, taskAccess},
		gitPushProxyPath:               {http.MethodGet, taskAccess},
		"/repo/git-push-evidence":      {http.MethodGet, taskAccess},
		"/repo/git-credential":         {http.MethodPost, taskAccess},
		"/repo/package-token":          {http.MethodPost, taskAccess},
		"/repo/gh-auth":                {http.MethodPost, taskAccess},
		"/repo/app-scope-policy":       {http.MethodGet, taskAccess},
		"/repo/gh-sync-pr":             {http.MethodPost, taskAccess},
		"/environments/start":          {http.MethodPost, taskAccess},
		"/environments/stop":           {http.MethodPost, taskAccess},
		"/environments/list":           {http.MethodPost, taskAccess},
		"/environments/focus":          {http.MethodPost, controlAccess},
		"/apps/cli/list":               {http.MethodGet, taskAccess},
		"/apps/cli/activate":           {http.MethodPost, taskAccess},
	}

	for _, route := range d.healthRoutes(time.Now()) {
		rule, ok := rules[route.path]
		if !ok || rule.access != route.access {
			t.Errorf("%s needs an explicit access rule, got %v", route.path, route.access)
			continue
		}
		delete(rules, route.path)
		t.Run(route.path, func(t *testing.T) {
			want := http.StatusUnauthorized
			if rule.access == publicAccess {
				want = http.StatusOK
			}
			requestPath := route.path
			switch route.path {
			case gitPushProxyPath:
				requestPath += "tevo-studio/fixture.git/info/refs?service=git-receive-pack"
			case "/repo/git-push-evidence":
				want = http.StatusForbidden
			}
			for _, credential := range []string{"", "Bearer fixture-task"} {
				if rule.access == taskAccess && credential != "" {
					credential = "Bearer " + token
				}
				req := httptest.NewRequest(rule.method, requestPath, nil)
				req.Header.Set("Authorization", credential)
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != want {
					t.Errorf("%s: HTTP %d, want %d", rule.method, rec.Code, want)
				}
			}
		})
	}
	if len(rules) != 0 {
		t.Errorf("obsolete access rules: %v", rules)
	}
	select {
	case <-calls:
		t.Fatal("unauthorized request called shutdown")
	default:
	}

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:19514/shutdown", nil)
	if err := controlauth.Authorize(req, dir); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("authorized shutdown: HTTP %d", rec.Code)
	}
	select {
	case <-calls:
	case <-time.After(time.Second):
		t.Fatal("authorized shutdown did not call shutdown")
	}
}
