package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type repoTokenTestTransport func(*http.Request) (*http.Response, error)

func (f repoTokenTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func repoTokenTestResponse(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestRepoTokenRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		attempts int
		wantErr  bool
	}{
		{name: "502", status: 502, attempts: 3, wantErr: true},
		{name: "503", status: 503, attempts: 3, wantErr: true},
		{name: "504", status: 504, attempts: 3, wantErr: true},
		{name: "500", status: 500, attempts: 1, wantErr: true},
		{name: "403", status: 403, attempts: 1, wantErr: true},
		{name: "408", status: 408, attempts: 1, wantErr: true},
		{name: "429", status: 429, attempts: 1, wantErr: true},
		{name: "404", status: 404, attempts: 1},
		{name: "unmanaged", status: 200, body: `{"managed":false}`, attempts: 1},
		{name: "invalid JSON", status: 200, body: "invalid", attempts: 1, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				attempts := 0
				client := NewClient("https://example.test")
				client.client.Transport = repoTokenTestTransport(func(_ *http.Request) (*http.Response, error) {
					attempts++
					return repoTokenTestResponse(tc.status, tc.body)
				})
				resp, err := client.issueGitHubRepoTokenWithRetry(t.Context(), activeRepoCheckoutTask{}, "https://github.com/acme/demo", ghRepoTokenLimits)
				if (err != nil) != tc.wantErr || (!tc.wantErr && (resp == nil || resp.Managed)) {
					t.Fatalf("token result = %+v, %v", resp, err)
				}
				if attempts != tc.attempts {
					t.Fatalf("attempts = %d, want %d", attempts, tc.attempts)
				}
			})
		})
	}
}

func TestRepoTokenRetriesAfterAttemptTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		client := NewClient("https://example.test")
		client.client.Transport = repoTokenTestTransport(func(req *http.Request) (*http.Response, error) {
			attempts++
			if attempts == 1 {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			return repoTokenTestResponse(http.StatusOK, `{"managed":true,"token":"synthetic"}`)
		})
		start := time.Now()
		resp, err := client.issueGitHubRepoTokenWithRetry(t.Context(), activeRepoCheckoutTask{}, "https://github.com/acme/demo", ghRepoTokenLimits)
		if err != nil || resp.Token != "synthetic" || attempts != 2 {
			t.Fatalf("token result = %+v, %v, %d attempts", resp, err, attempts)
		}
		if elapsed := time.Since(start); elapsed >= 8*time.Second {
			t.Fatalf("retry took %v, want less than the gh caller deadline", elapsed)
		}
	})
}

func TestRepoTokenRetryStopsOnCancellationDuringBackoff(t *testing.T) {
	for _, cancelled := range []string{"caller", "task"} {
		t.Run(cancelled, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				callerCtx, cancelCaller := context.WithCancel(t.Context())
				defer cancelCaller()
				taskCtx, cancelTask := context.WithCancel(t.Context())
				defer cancelTask()
				attempts := 0
				client := NewClient("https://example.test")
				client.client.Transport = repoTokenTestTransport(func(_ *http.Request) (*http.Response, error) {
					attempts++
					return nil, io.EOF
				})
				done := make(chan error, 1)
				go func() {
					_, err := client.issueGitHubRepoTokenWithRetry(callerCtx, activeRepoCheckoutTask{TaskCtx: taskCtx}, "https://github.com/acme/demo", ghRepoTokenLimits)
					done <- err
				}()
				synctest.Wait()
				if cancelled == "task" {
					cancelTask()
				} else {
					cancelCaller()
				}
				synctest.Wait()
				select {
				case err := <-done:
					if !errors.Is(err, context.Canceled) || attempts != 1 {
						t.Fatalf("result = %v, %d attempts, want cancellation after one attempt", err, attempts)
					}
				default:
					t.Fatal("cancellation did not interrupt backoff")
				}
			})
		})
	}
}

func TestManagedRepoTokenDoesNotCacheTransientFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempts := 0
		client := NewClient("https://example.test")
		client.client.Transport = repoTokenTestTransport(func(_ *http.Request) (*http.Response, error) {
			attempts++
			if attempts <= 3 {
				return repoTokenTestResponse(http.StatusBadGateway, "temporary gateway error")
			}
			return repoTokenTestResponse(http.StatusOK, `{"managed":true,"token":"synthetic"}`)
		})
		token := managedRepoToken{client: client}
		const repoURL = "https://github.com/acme/demo"
		if _, err := token.get(t.Context(), repoURL); err == nil || attempts != 3 {
			t.Fatalf("first lookup = %v, %d attempts, want exhausted retries", err, attempts)
		}
		for range 2 {
			resp, err := token.get(t.Context(), repoURL)
			if err != nil || resp.Token != "synthetic" || attempts != 4 {
				t.Fatalf("next lookup = %+v, %v, %d total attempts", resp, err, attempts)
			}
		}
	})
}

func TestRepoTokenSlowResponseAtCallSites(t *testing.T) {
	const repoURL = "https://github.com/acme/demo.git"
	for _, tc := range []struct {
		name           string
		callerDeadline time.Duration
	}{
		{name: "git-credential", callerDeadline: 10 * time.Second},
		{name: "checkout", callerDeadline: 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				workDir := t.TempDir()
				cache := &recordingRepoCache{lookupPath: t.TempDir()}
				d := newTestDaemonForHealth(t, "https://example.test")
				d.repoCache = cache
				settings := json.RawMessage(`{"agent_git_identity_mode":"bot"}`)
				d.workspaces["ws-1"] = newWorkspaceState("ws-1", nil, "v1", []RepoData{{URL: repoURL}}, settings)
				d.registerActiveRepoCheckoutTask("mat_slow", activeRepoCheckoutTask{
					WorkspaceID: "ws-1", TaskID: "task-1", WorkDir: workDir, AgentGitIdentityMode: "bot",
				})

				mints := 0
				d.client.client.Transport = repoTokenTestTransport(func(req *http.Request) (*http.Response, error) {
					switch req.URL.Path {
					case "/api/daemon/workspaces/ws-1/repos":
						return repoTokenTestResponse(http.StatusOK, `{"workspace_id":"ws-1","repos":[{"url":"`+repoURL+`"}],"repos_version":"v1","settings":`+string(settings)+`}`)
					case "/api/daemon/workspaces/ws-1/github/repo-token":
						mints++
						timer := time.NewTimer(6 * time.Second)
						defer timer.Stop()
						select {
						case <-req.Context().Done():
							return nil, req.Context().Err()
						case <-timer.C:
							return repoTokenTestResponse(http.StatusOK, `{"managed":true,"token":"synthetic","owner":"acme","repo":"demo"}`)
						}
					default:
						t.Errorf("unexpected request path %q", req.URL.Path)
						return repoTokenTestResponse(http.StatusNotFound, "")
					}
				})

				ctx, cancel := context.WithTimeout(t.Context(), tc.callerDeadline)
				defer cancel()
				rec := httptest.NewRecorder()
				if tc.name == "git-credential" {
					req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/repo/git-credential",
						strings.NewReader("protocol=https\nhost=github.com\npath=acme/demo.git\n\n"))
					req.Header.Set("Authorization", "Bearer mat_slow")
					d.gitCredentialHandler().ServeHTTP(rec, req)
				} else {
					payload, err := json.Marshal(repoCheckoutRequest{URL: repoURL, WorkspaceID: "ws-1", TaskID: "task-1", WorkDir: workDir})
					if err != nil {
						t.Fatal(err)
					}
					req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/repo/checkout", bytes.NewReader(payload))
					req.Header.Set("Authorization", "Bearer mat_slow")
					d.repoCheckoutHandler().ServeHTTP(rec, req)
				}

				if rec.Code != http.StatusOK || mints != 1 {
					t.Fatalf("6s answer: status = %d, attempts = %d, body = %q; want 200 after one attempt", rec.Code, mints, rec.Body.String())
				}
				if tc.name == "git-credential" && !strings.Contains(rec.Body.String(), "password=synthetic\n") {
					t.Fatalf("credential helper returned %q", rec.Body.String())
				}
				if tc.name == "checkout" && cache.lastCreateParams().GitIdentity == nil {
					t.Fatal("checkout did not create a managed worktree")
				}
			})
		})
	}
}
