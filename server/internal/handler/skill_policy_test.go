package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
)

func browserSkillRequest(r *http.Request) *http.Request {
	return r.WithContext(middleware.WithPrincipal(r.Context(), middleware.Principal{UserID: r.Header.Get("X-User-ID"), CredentialType: middleware.CredentialSessionCookie, Client: auth.SessionClientLogin}))
}

type skillPolicyTransport struct{ calls int }

func (s *skillPolicyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	s.calls++
	resp := &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}, Request: r}
	if strings.Contains(r.URL.Path, "redirect-test") {
		resp.StatusCode = 302
		resp.Header.Set("Location", "https://www.skills.sh/a/b/c")
	}
	if r.URL.Hostname() == "api.github.com" && strings.HasPrefix(r.URL.Path, "/repos/example/moved-skill") {
		resp.StatusCode = 301
		resp.Header.Set("Location", "https://api.github.com/repositories/123")
	}
	return resp, nil
}

func TestSkillSourcePolicy(t *testing.T) {
	for _, raw := range []string{"skills.sh", "HTTPS://WWW.Skills.Sh:443/a/b/c", "github.com/VerCel/repo", "github.com/%76ercel-labs/repo", "https://github.com//vercel/skills"} {
		if _, _, err := detectImportSource(raw); err == nil || !strings.Contains(err.Error(), "blocked in this workspace") {
			t.Errorf("not blocked: %s (%v)", raw, err)
		}
	}
	if testHandler == nil {
		t.Skip("database not available")
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	member := createRuntimeLocalSkillTestMember(t, "member")
	admin := createRuntimeLocalSkillTestMember(t, "admin")
	for i, src := range []struct {
		kind, url       string
		allowed         bool
		redirectMessage string
	}{
		{"skills_sh", "https://skills.sh/a/b/c", false, ""},
		{"github", "https://www.skills.sh/a/b/c", false, ""},
		{"github", "https://github.com/vercel-labs/a", false, ""},
		{"github", "https://github.com/vercel/a", false, ""},
		{"clawhub", "https://clawhub.ai/a/redirect-test", false, "blocked in this workspace"},
		{"clawhub", "https://clawhub.ai/a/example", true, ""},
		{"github", "https://github.com/vercel-example/a", true, ""},
		{"github", "https://github.com/example/moved-skill", false, "Use the current GitHub repository URL"},
	} {
		id := createImportTargetSkillWithConfig(t, fmt.Sprintf("policy-%d", i), member, fmt.Sprintf(`{"origin":{"type":%q,"source_url":%q}}`, src.kind, src.url), nil)
		for _, caller := range []struct {
			user   string
			cred   middleware.CredentialType
			client string
		}{
			{testUserID, "session_cookie", "login"},
			{member, "session_cookie", "login"},
			{admin, "session_cookie", "login"},
			{testUserID, "session_cookie", "cli_code"},
			{testUserID, "session_bearer", "login"},
			{testUserID, "pat", ""},
			{testUserID, "mcp_oauth", ""},
			{testUserID, "task_token", ""},
			{testUserID, "daemon_token", ""},
		} {
			for _, route := range []string{"import", "refresh"} {
				t.Run(fmt.Sprintf("%d/%s/%s/%s/%s", i, route, caller.cred, caller.client, caller.user), func(t *testing.T) {
					tr := &skillPolicyTransport{}
					http.DefaultTransport = tr
					req := newRequestAsUser(caller.user, "POST", "/api/skills/"+route, map[string]string{"url": src.url})
					req = req.WithContext(middleware.WithPrincipal(req.Context(), middleware.Principal{UserID: caller.user, CredentialType: caller.cred, Client: caller.client}))
					w := httptest.NewRecorder()
					if route == "import" {
						testHandler.ImportSkill(w, req)
					} else {
						testHandler.RefreshSkill(w, withURLParams(req, "id", id))
					}
					owner := caller.user == testUserID && caller.cred == "session_cookie" && caller.client == "login"
					if owner && src.allowed {
						if tr.calls == 0 {
							t.Errorf("expected upstream fetch: %d %s", w.Code, w.Body.String())
						}
						return
					}
					want := 0
					message := "blocked in this workspace"
					if owner && src.redirectMessage != "" {
						want = 1
						message = src.redirectMessage
					}
					if w.Code != 403 || tr.calls != want || owner && !strings.Contains(w.Body.String(), message) {
						t.Errorf("calls=%d want=%d status=%d %s", tr.calls, want, w.Code, w.Body.String())
					}
				})
			}
		}
	}
}
