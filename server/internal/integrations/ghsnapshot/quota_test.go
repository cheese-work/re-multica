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
			if _, err := c.restGet(ctx, 1, "/repos/o/r/pulls/1"); err != nil {
				t.Fatal(err)
			}
			before := coldReads.Load()
			_, err := c.restGet(ctx, 1, "/repos/o/r/pulls/2")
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
				_, err = c.restGet(ctx, 1, "/repos/o/r/pulls/1")
				if !errors.As(err, &limited) || !limited.Shed || warmReads.Load() != warm {
					t.Fatalf("warm read error = %v, reached GitHub = %v", err, warmReads.Load() != warm)
				}
			} else if err != nil || coldReads.Load() != before+1 {
				t.Fatalf("allowed read error = %v, GitHub requests = %d", err, coldReads.Load()-before)
			}
			before = writes.Load()
			if err := c.PostCommitStatus(ctx, 1, "/repos/o/r/statuses/sha", "success", "ci", "passed", "https://github.com/o/r/pull/1"); err != nil || writes.Load() != before+1 {
				t.Fatalf("write error = %v, GitHub requests = %d", err, writes.Load()-before)
			}
			if _, err := c.restGet(ctx, 2, "/repos/o/r/pulls/2"); err != nil {
				t.Fatalf("second installation read: %v", err)
			}
			current = reset.Add(time.Second)
			if _, err := c.restGet(ctx, 1, "/repos/o/r/pulls/2"); err != nil {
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
		body, err := c.restGet(t.Context(), 1, "/repos/o/r/pulls/1")
		if err != nil || string(body) != `{"title":"saved"}` {
			t.Errorf("body = %s, error = %v", body, err)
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
				_, err := c.restGet(t.Context(), 1, "/repos/o/r/pulls/1")
				done <- err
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

func TestRESTMergeGateDoesNotJoinSnapshotRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var hits atomic.Int32
		c := newTestClient(t, "http://example.invalid")
		c.tokens[1] = cachedToken{token: "test", expiry: c.now().Add(time.Hour)}
		c.httpClient.Transport = quotaTransport(func(*http.Request) (*http.Response, error) {
			held := true
			if hits.Add(1) == 1 {
				<-release
				held = false
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"held":%t}`, held)))}, nil
		})
		const path = "/repos/o/r/pulls/1"
		snapshot := make(chan error, 1)
		go func() {
			_, err := c.restGet(t.Context(), 1, path)
			snapshot <- err
		}()
		synctest.Wait()

		gate := make(chan error, 1)
		var pr struct{ Held bool }
		go func() { gate <- c.GetFreshJSON(t.Context(), 1, path, &pr) }()
		synctest.Wait()
		count := hits.Load()
		close(release)

		if err := <-snapshot; err != nil {
			t.Fatal(err)
		}
		if err := <-gate; err != nil || !pr.Held || count != 2 {
			t.Fatalf("merge gate before snapshot returned: held = %t, requests = %d, err = %v", pr.Held, count, err)
		}
	})
}

func TestReviewDecisionGraphQLHeadroom(t *testing.T) {
	reset := time.Now().Add(time.Hour)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"test","permissions":{"statuses":"write"}}`)
		case "/graphql":
			hits.Add(1)
			w.Header().Set("X-RateLimit-Resource", "graphql")
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "499")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"headRefOid":"sha","reviewDecision":"APPROVED"}}}}`)
		case "/repos/o/r/statuses/sha":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, "{}")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("GITHUB_API_HEADROOM_FLOOR", "")
	c := newTestClient(t, srv.URL)
	if got := fetchReviewDecision(t.Context(), c, 1, "o", "r", 1, "sha"); got == nil || *got != "APPROVED" {
		t.Fatalf("initial GraphQL decision = %v", got)
	}
	if got := fetchReviewDecision(t.Context(), c, 1, "o", "r", 1, "sha"); got != nil || hits.Load() != 1 {
		t.Fatalf("below-floor GraphQL decision = %v, requests = %d", got, hits.Load())
	}
	if err := c.PostCommitStatus(t.Context(), 1, "/repos/o/r/statuses/sha", "success", "ci", "passed", "https://github.com/o/r/pull/1"); err != nil {
		t.Fatalf("write below floor: %v", err)
	}
}

func TestProxyReadQuotaBuckets(t *testing.T) {
	t.Setenv("GITHUB_API_HEADROOM_FLOOR", "500")
	now := time.Now()
	reset := now.Add(time.Hour).Unix()
	var probes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"test"}`)
		case "/rate_limit":
			probes.Add(1)
			fmt.Fprintf(w, `{"resources":{"core":{"limit":6000,"remaining":900,"reset":%d},"graphql":{"limit":5000,"remaining":400,"reset":%d}}}`, reset, reset)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL)
	c.now = func() time.Time { return now }
	if wait := c.AdmitProxyRead(t.Context(), 1, "graphql"); wait <= 0 {
		t.Fatal("cold GraphQL read was admitted below the floor")
	}
	if wait := c.AdmitProxyRead(t.Context(), 1, "core"); wait != 0 {
		t.Fatalf("REST read was deferred for %s with core quota above its floor", wait)
	}
	c.CountRepoGrant(1)
	core, graphql, rows := c.QuotaStatus(t.Context(), []int64{1})
	if probes.Load() != 1 || core[1].Remaining != 900 || core[1].Throttled || graphql[1].Remaining != 400 || !graphql[1].Throttled {
		t.Fatalf("probes=%d core=%+v graphql=%+v", probes.Load(), core[1], graphql[1])
	}
	want := []CallerStat{
		{Class: "broker repo grant", Network: 1},
		{Class: "gh read core", Admitted: 1},
		{Class: "gh read graphql", Shed: 1},
	}
	if len(rows) != len(want) {
		t.Fatalf("callers = %+v, want %+v", rows, want)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Fatalf("caller = %+v, want %+v", rows[i], want[i])
		}
	}
	now = time.Unix(reset+1, 0)
	if wait := c.AdmitProxyRead(t.Context(), 1, "graphql"); wait != 0 {
		t.Fatalf("read still deferred for %s after reset", wait)
	}
}
