package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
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
				resp, err := client.issueGitHubRepoTokenWithRetry(t.Context(), activeRepoCheckoutTask{}, "https://github.com/acme/demo")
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
		resp, err := client.issueGitHubRepoTokenWithRetry(t.Context(), activeRepoCheckoutTask{}, "https://github.com/acme/demo")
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
					_, err := client.issueGitHubRepoTokenWithRetry(callerCtx, activeRepoCheckoutTask{TaskCtx: taskCtx}, "https://github.com/acme/demo")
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
