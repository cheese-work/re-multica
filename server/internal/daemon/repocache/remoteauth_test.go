package repocache

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestWithRemoteAuthFor_ScopesHeaderToRemoteURL(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	// A pre-existing env-scoped config entry must survive.
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_0", "Host User")

	const remote = "https://github.com/acme/demo.git"
	var asked []string
	ctx := WithRemoteAuth(context.Background(), func(_ context.Context, remoteURL string) (string, string, bool, error) {
		asked = append(asked, remoteURL)
		return "x-access-token", "ghs_scoped", remoteURL == remote, nil
	})

	authed, err := withRemoteAuthFor(ctx, remote)
	if err != nil {
		t.Fatal(err)
	}
	want := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_scoped"))
	get := func(ctx context.Context, url string) string {
		out, _ := newGitCommandContext(ctx, "config", "--get-urlmatch", "http.extraheader", url).Output()
		return strings.TrimSpace(string(out))
	}
	if got := get(authed, remote+"/info/refs"); got != want {
		t.Fatalf("header for the authorized remote = %q, want %q", got, want)
	}
	if got := get(authed, "https://github.com/acme/other.git/info/refs"); got != "" {
		t.Fatalf("header leaked to another repository: %q", got)
	}
	if out, _ := newGitCommandContext(authed, "config", "--get", "user.name").Output(); strings.TrimSpace(string(out)) != "Host User" {
		t.Fatalf("pre-existing GIT_CONFIG entry lost: %q", out)
	}

	// A remote the func declines gets no header, and no func means no lookup.
	declined, err := withRemoteAuthFor(ctx, "https://github.com/acme/other.git")
	if err != nil {
		t.Fatal(err)
	}
	if got := get(declined, "https://github.com/acme/other.git/info/refs"); got != "" {
		t.Fatalf("declined remote got a header: %q", got)
	}
	if len(asked) != 2 {
		t.Fatalf("auth func calls = %v, want 2", asked)
	}
	withoutAuth, err := withRemoteAuthFor(context.Background(), remote)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := remoteAuthFromContext(withoutAuth); ok {
		t.Fatal("expected no credentials without a RemoteAuthFunc")
	}
}

func isolateRemoteAuthGitConfig(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_COUNT", "")
	t.Setenv("GIT_ASKPASS", "")
	t.Setenv("SSH_ASKPASS", "")
}

func tokenContext(remote, token string) context.Context {
	ctx, _ := withRemoteAuthFor(WithRemoteAuth(context.Background(), func(_ context.Context, remoteURL string) (string, string, bool, error) {
		return "x-access-token", token, remoteURL == remote, nil
	}), remote)
	return ctx
}

// Git keeps sending extraHeader after a redirect without matching the new URL,
// so a redirect must not carry the token to another repository or host.
func TestRemoteAuth_TokenDoesNotFollowRedirects(t *testing.T) {
	isolateRemoteAuthGitConfig(t)
	const token = "ghs_redirect_secret"

	var mu sync.Mutex
	leaked := map[string]string{}
	record := func(where string, r *http.Request) {
		if h := r.Header.Get("Authorization"); h != "" {
			mu.Lock()
			leaked[where+" "+r.URL.Path] = h
			mu.Unlock()
		}
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record("other-host", r)
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer other.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/acme/demo.git/"):
			// Same host, another repository.
			http.Redirect(w, r, "/acme/other.git/"+strings.TrimPrefix(r.URL.Path, "/acme/demo.git/")+"?"+r.URL.RawQuery, http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/acme/cross.git/"):
			http.Redirect(w, r, other.URL+r.URL.Path+"?"+r.URL.RawQuery, http.StatusFound)
		default:
			record("same-host", r)
			http.Error(w, "nope", http.StatusNotFound)
		}
	}))
	defer origin.Close()

	for _, repo := range []string{"/acme/demo.git", "/acme/cross.git"} {
		remote := origin.URL + repo
		dest := filepath.Join(t.TempDir(), "bare.git")
		if err := gitCloneBareFullContext(tokenContext(remote, token), remote, dest); err == nil {
			t.Fatalf("clone of redirecting remote %s unexpectedly succeeded", repo)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(leaked) != 0 {
		t.Fatalf("token sent to a redirect target: %v", leaked)
	}
}

// Host tracing settings must not print the token, and Git output that reaches
// errors and logs must not carry it either.
func TestRemoteAuth_TokenStaysOutOfTracesAndErrors(t *testing.T) {
	isolateRemoteAuthGitConfig(t)
	const token = "ghs_trace_secret"
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	traceDir := t.TempDir()
	t.Setenv("GIT_TRACE", "1")
	t.Setenv("GIT_TRACE_CURL", "1")
	t.Setenv("GIT_TRACE_REDACT", "0")
	t.Setenv("GIT_CURL_VERBOSE", "1")
	t.Setenv("GIT_TRACE2_EVENT", filepath.Join(traceDir, "event"))
	t.Setenv("GIT_TRACE2", filepath.Join(traceDir, "normal"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Echo the credential back, as a misbehaving proxy might, and fail.
		http.Error(w, "denied for "+r.Header.Get("Authorization"), http.StatusForbidden)
	}))
	defer srv.Close()
	remote := srv.URL + "/acme/demo.git"
	err := gitCloneBareFullContext(tokenContext(remote, token), remote, filepath.Join(t.TempDir(), "bare.git"))
	if err == nil {
		t.Fatal("clone unexpectedly succeeded")
	}
	for _, secret := range []string{basic, token} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("clone error carries the credential:\n%s", err)
		}
	}
	entries, _ := os.ReadDir(traceDir)
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(traceDir, e.Name()))
		if strings.Contains(string(raw), basic) || strings.Contains(string(raw), token) {
			t.Fatalf("trace file %s carries the credential", e.Name())
		}
	}
}

func TestRequiredRemoteAuthClearsHostGitCredentialConfig(t *testing.T) {
	const remote = "https://github.com/example/alpha.git"
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "credential.helper")
	t.Setenv("GIT_CONFIG_VALUE_0", "fixture-host-helper")
	t.Setenv("GIT_ASKPASS", "fixture-host-askpass")
	ctx := WithRequiredRemoteAuth(t.Context(), func(_ context.Context, got string) (string, string, bool, error) {
		return "x-access-token", "fixture-alpha", got == remote, nil
	})
	for _, outside := range []string{"", "https://github.com/example/beta.git"} {
		if _, err := withRemoteAuthFor(ctx, outside); err == nil {
			t.Error("required credentials must prevent a host-auth fallback")
		}
	}
	auth, err := withRemoteAuthFor(ctx, remote)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range gitEnvForContext(auth) {
		if strings.Contains(entry, "fixture-host-") {
			t.Error("scoped checkout inherited host-side Git credentials")
		}
	}
	out, err := newGitCommandContext(auth, "config", "--get-all", "credential.helper").Output()
	if err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("scoped child credential.helper output=%q error=%v", out, err)
	}
}
