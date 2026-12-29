package repocache

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"slices"
	"strings"
)

// RemoteAuthFunc returns HTTP Basic credentials for remoteURL, or ok=false to
// leave the remote to the host's own Git credentials. It is consulted only for
// cache operations that contact a remote (initial clone and refresh fetch).
type RemoteAuthFunc func(ctx context.Context, remoteURL string) (username, password string, ok bool, err error)

type remoteAuthFuncKey struct{}
type remoteAuthEnvKey struct{}
type remoteAuthRequiredKey struct{}

// remoteAuthEnv is what a context carries once credentials were resolved for
// one remote: the per-command Git config that sends them, and the secret
// strings that must never come back out of a Git command's output.
type remoteAuthEnv struct {
	config  [][2]string
	secrets []string
}

// WithRemoteAuth makes the cache's clone and fetch of a repository ask fn for
// credentials before contacting the remote. Managed Bot mode uses it so a
// runtime with no host GitHub credentials can still populate and refresh its
// cache with the workspace GitHub App token (multica-ai/multica#12723).
func WithRemoteAuth(ctx context.Context, fn RemoteAuthFunc) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, remoteAuthFuncKey{}, fn)
}

// WithRequiredRemoteAuth makes a scoped checkout refuse host Git credentials.
func WithRequiredRemoteAuth(ctx context.Context, fn RemoteAuthFunc) context.Context {
	return context.WithValue(WithRemoteAuth(ctx, fn), remoteAuthRequiredKey{}, true)
}

// withRemoteAuthFor resolves credentials for remoteURL and returns a context
// whose Git commands send them only to that URL. The credentials travel as
// per-command GIT_CONFIG_* environment entries: never in the URL, never in a
// config file, so nothing is left behind in the shared cache.
func withRemoteAuthFor(ctx context.Context, remoteURL string) (context.Context, error) {
	fn, _ := ctx.Value(remoteAuthFuncKey{}).(RemoteAuthFunc)
	remoteURL = strings.TrimSpace(remoteURL)
	required, _ := ctx.Value(remoteAuthRequiredKey{}).(bool)
	if fn == nil || remoteURL == "" {
		if required {
			return ctx, errors.New("repository remote credentials are required")
		}
		return ctx, nil
	}
	username, password, ok, err := fn(ctx, remoteURL)
	if err != nil {
		return ctx, err
	}
	if !ok || password == "" {
		if required {
			return ctx, errors.New("repository remote credentials are required")
		}
		return ctx, nil
	}
	basic := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	// http.<url>.extraHeader matches by URL prefix, so the header reaches this
	// repository only. An empty value first clears any extraHeader the host
	// configured for the same URL, so it cannot be sent alongside. Git sends
	// extraHeader on to wherever a redirect points without matching the new
	// URL again, so redirects are refused for this remote rather than letting
	// the token follow one to another repository or host.
	header := "http." + remoteURL + ".extraHeader"
	return context.WithValue(ctx, remoteAuthEnvKey{}, remoteAuthEnv{
		config: [][2]string{
			{header, ""},
			{header, "Authorization: Basic " + basic},
			{"http." + remoteURL + ".followRedirects", "false"},
		},
		secrets: []string{basic, password},
	}), nil
}

func remoteAuthFromContext(ctx context.Context) (remoteAuthEnv, bool) {
	if ctx == nil {
		return remoteAuthEnv{}, false
	}
	auth, ok := ctx.Value(remoteAuthEnvKey{}).(remoteAuthEnv)
	return auth, ok
}

type noLazyFetchKey struct{}

// withNoLazyFetch disables promisor lazy fetching for local-only cache probes
// so checking whether a commit exists in a partial clone never contacts origin
// or leaves a dangling, treeless commit behind.
func withNoLazyFetch(ctx context.Context) context.Context {
	return context.WithValue(ctx, noLazyFetchKey{}, true)
}

func noLazyFetchFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(noLazyFetchKey{}).(bool)
	return v
}

// gitEnvForContext is gitEnv plus the context's remote credentials, if any.
// A command that carries credentials also runs with Git and curl tracing
// forced off: GIT_TRACE_CURL with GIT_TRACE_REDACT=0, GIT_CURL_VERBOSE, or a
// Trace2 target inherited from the host would otherwise print the header.
func gitEnvForContext(ctx context.Context) []string {
	var env []string
	auth, ok := remoteAuthFromContext(ctx)
	if !ok {
		env = gitEnv()
	} else {
		base := os.Environ()
		config := auth.config
		if required, _ := ctx.Value(remoteAuthRequiredKey{}).(bool); required {
			base = slices.DeleteFunc(base, func(kv string) bool {
				name, _, _ := strings.Cut(kv, "=")
				name = strings.ToUpper(name)
				return strings.HasPrefix(name, "GIT_CONFIG") || name == "GIT_ASKPASS" || name == "SSH_ASKPASS"
			})
			base = append(base, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
			config = append(slices.Clone(config), [2]string{"credential.helper", ""}, [2]string{"core.askPass", ""})
		}
		inherited := gitEnvWithBaseConfig(base, config)
		env = inherited[:0:0]
		for _, kv := range inherited {
			name, _, _ := strings.Cut(kv, "=")
			if strings.HasPrefix(strings.ToUpper(name), "GIT_TRACE") || strings.EqualFold(name, "GIT_CURL_VERBOSE") {
				continue
			}
			env = append(env, kv)
		}
		env = append(env,
			"GIT_TRACE_REDACT=1",
			"GIT_TRACE2=0",
			"GIT_TRACE2_PERF=0",
			"GIT_TRACE2_EVENT=0",
		)
	}
	if noLazyFetchFromContext(ctx) {
		env = append(env, "GIT_NO_LAZY_FETCH=1")
	}
	return env
}

// scrubRemoteAuth removes the context's credentials from Git output before it
// reaches an error message, a log line, or a checkout response.
func scrubRemoteAuth(ctx context.Context, out []byte) []byte {
	auth, ok := remoteAuthFromContext(ctx)
	if !ok || len(out) == 0 {
		return out
	}
	text := string(out)
	for _, secret := range auth.secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[REDACTED]")
		}
	}
	return []byte(text)
}

// withRemoteAuthForCache is withRemoteAuthFor for a fetch of an existing bare
// cache: the credentials are scoped to its origin URL, the URL the fetch
// contacts. Without a RemoteAuthFunc it costs nothing.
func withRemoteAuthForCache(ctx context.Context, barePath string) (context.Context, error) {
	if _, ok := ctx.Value(remoteAuthFuncKey{}).(RemoteAuthFunc); !ok {
		return ctx, nil
	}
	out, err := runGitOutputContext(ctx, "-C", barePath, "config", "--get", "remote.origin.url")
	if err != nil {
		return ctx, err
	}
	return withRemoteAuthFor(ctx, strings.TrimSpace(string(out)))
}
