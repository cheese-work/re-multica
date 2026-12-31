package handler

import (
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
)

var errBlockedSkillSource = errors.New("this source is blocked in this workspace")
var errGitHubRepositoryRedirect = errors.New("GitHub redirected to a repository ID that cannot be checked against workspace policy. Use the current GitHub repository URL.")

// Hosted imports and refreshes require an interactive owner session until
// they can go through the config approval flow.
func (h *Handler) requireSkillImportOwner(w http.ResponseWriter, r *http.Request, workspaceID, userID string) bool {
	p, ok := middleware.PrincipalFromContext(r.Context())
	if !ok || p.CredentialType != middleware.CredentialSessionCookie || p.Client != auth.SessionClientLogin || p.UserID != userID || p.AgentID != "" || p.TaskID != "" {
		writeError(w, http.StatusForbidden, "only the workspace owner signed in through the browser can import or refresh a hosted skill")
		return false
	}
	return h.requireWorkspaceCapability(w, r, workspaceID, capability.SkillImportHosted)
}

func blockedSkillSource(u *url.URL) bool {
	host := strings.TrimRight(strings.ToLower(u.Hostname()), ".")
	if host == "skills.sh" || strings.HasSuffix(host, ".skills.sh") {
		return true
	}
	p := strings.TrimLeft(strings.ToLower(u.Path), "/")
	switch host {
	case "api.github.com":
		if !strings.HasPrefix(p, "repos/") {
			return true
		}
		p = strings.TrimPrefix(p, "repos/")
	case "github.com", "www.github.com", "raw.githubusercontent.com", "codeload.github.com":
	default:
		return false
	}
	owner, _, _ := strings.Cut(p, "/")
	return owner == "vercel" || owner == "vercel-labs" || path.Clean("/"+p) != "/"+strings.TrimSuffix(p, "/")
}

// Repository lookups may fall back to another endpoint on error. Keep
// refusals sticky across the whole fetch, including parallel file requests.
type skillSourceTransport struct{ refusal atomic.Pointer[error] }

func (s *skillSourceTransport) refuse(err error) error {
	s.refusal.CompareAndSwap(nil, &err)
	return *s.refusal.Load()
}

func (s *skillSourceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := s.refusal.Load(); err != nil {
		return nil, *err
	}
	if strings.EqualFold(req.URL.Hostname(), "api.github.com") &&
		strings.HasPrefix(strings.ToLower(req.URL.Path), "/repositories/") {
		return nil, s.refuse(errGitHubRepositoryRedirect)
	}
	if blockedSkillSource(req.URL) {
		return nil, s.refuse(errBlockedSkillSource)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func (s *skillSourceTransport) client() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: s, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.Scheme != "https" || req.URL.User != nil || !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			return s.refuse(errBlockedSkillSource)
		}
		return nil
	}}
}
