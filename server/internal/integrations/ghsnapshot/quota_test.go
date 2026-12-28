package ghsnapshot

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestRESTWriteHeadroom(t *testing.T) {
	now := time.Now()
	reset := now.Add(10 * time.Minute)
	var warmReads, coldReads, writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/1/access_tokens", "/app/installations/2/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"test","expires_at":%q,"permissions":{"statuses":"write"}}`, reset.Add(time.Hour).Format(time.RFC3339))
		case "/repos/o/r/pulls/1", "/repos/o/r/pulls/2":
			if r.URL.Path == "/repos/o/r/pulls/2" {
				coldReads.Add(1)
			} else {
				warmReads.Add(1)
				w.Header().Set("ETag", `"warm"`)
			}
			w.Header().Set("X-RateLimit-Limit", "6000")
			w.Header().Set("X-RateLimit-Remaining", "550")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			fmt.Fprint(w, "{}")
		case "/repos/o/r/statuses/sha":
			if r.Method == http.MethodPost {
				writes.Add(1)
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, "{}")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name, floor string
		shed        bool
	}{{"default", "", true}, {"override", "551", true}, {"disabled", "0", false}, {"lowered", "550", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GITHUB_API_HEADROOM_FLOOR", tc.floor)
			current := now
			c := NewClient("123", newTestClient(t, srv.URL).privateKey, srv.URL, srv.Client())
			c.now = func() time.Time { return current }
			ctx := t.Context()
			var body map[string]any
			if err := c.GetJSON(ctx, 1, "/repos/o/r/pulls/1", &body); err != nil {
				t.Fatal(err)
			}
			before := coldReads.Load()
			err := c.GetJSON(ctx, 1, "/repos/o/r/pulls/2", &body)
			if tc.shed {
				var limited *RateLimitError
				if !errors.As(err, &limited) || !limited.Shed || coldReads.Load() != before {
					t.Fatalf("cold read error = %v, reached GitHub = %v", err, coldReads.Load() != before)
				}
				_, err = FetchPRSnapshot(ctx, c, 1, "o", "r", 2)
				if !errors.As(err, &limited) || !limited.Shed || coldReads.Load() != before {
					t.Fatalf("snapshot error = %v, reached GitHub = %v", err, coldReads.Load() != before)
				}
				warm := warmReads.Load()
				if err := c.GetJSON(ctx, 1, "/repos/o/r/pulls/1", &body); err != nil || warmReads.Load() != warm {
					t.Fatalf("fresh cached read error = %v, reached GitHub = %v", err, warmReads.Load() != warm)
				}
				current = now.Add(3 * time.Minute)
				err = c.GetJSON(ctx, 1, "/repos/o/r/pulls/1", &body)
				if !errors.As(err, &limited) || !limited.Shed || warmReads.Load() != warm {
					t.Fatalf("stale cached read error = %v, reached GitHub = %v", err, warmReads.Load() != warm)
				}
			} else if err != nil || coldReads.Load() != before+1 {
				t.Fatalf("allowed read error = %v, GitHub requests = %d", err, coldReads.Load()-before)
			}
			before = writes.Load()
			if err := c.PostCommitStatus(ctx, 1, "/repos/o/r/statuses/sha", "success", "ci", "passed"); err != nil || writes.Load() != before+1 {
				t.Fatalf("write error = %v, GitHub requests = %d", err, writes.Load()-before)
			}
			if err := c.GetJSON(ctx, 2, "/repos/o/r/pulls/2", &body); err != nil {
				t.Fatalf("second installation read: %v", err)
			}
			current = reset.Add(time.Second)
			if err := c.GetJSON(ctx, 1, "/repos/o/r/pulls/2", &body); err != nil {
				t.Fatalf("after reset: %v", err)
			}
		})
	}
}

func TestRESTRevalidatesCachedBody(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/access_tokens") {
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"test","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
			return
		}
		want := ""
		if hits.Add(1) > 1 {
			want = `"v1"`
		}
		if got := r.Header.Get("If-None-Match"); got != want {
			t.Errorf("If-None-Match = %q, want %q", got, want)
		}
		w.Header().Set("ETag", `"v1"`)
		if want != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		fmt.Fprint(w, `{"title":"saved"}`)
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	for range 2 {
		var body struct{ Title string }
		if err := c.GetJSON(t.Context(), 1, "/repos/o/r/pulls/1", &body); err != nil || body.Title != "saved" {
			t.Errorf("title = %q, error = %v", body.Title, err)
		}
	}
	if count := hits.Load(); count != 2 {
		t.Errorf("GitHub requests = %d, want 2", count)
	}
}

type quotaTransport func(*http.Request) (*http.Response, error)

func (f quotaTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRESTCoalescesConcurrentReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var hits atomic.Int32
		c := newTestClient(t, "http://example.invalid")
		c.tokens[1] = cachedToken{token: "test", expiry: c.now().Add(time.Hour)}
		c.httpClient.Transport = quotaTransport(func(*http.Request) (*http.Response, error) {
			hits.Add(1)
			<-release
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})
		const readers = 8
		done := make(chan error, readers)
		for range readers {
			go func() {
				var body map[string]any
				done <- c.GetJSON(t.Context(), 1, "/repos/o/r/pulls/1", &body)
			}()
		}
		synctest.Wait()
		close(release)
		for range readers {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
		if count := hits.Load(); count != 1 {
			t.Errorf("GitHub requests = %d, want 1", count)
		}
	})
}
