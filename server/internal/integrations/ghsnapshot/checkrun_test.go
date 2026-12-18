package ghsnapshot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCreateCheckRun_SuccessAndDenied(t *testing.T) {
	var gotAuth, gotPath, gotMethod string
	var gotReq CheckRunRequest
	statusToReturn := http.StatusCreated

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/access_tokens") {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_check_secret","expires_at":"` +
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`))
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		gotMethod = r.Method
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		w.WriteHeader(statusToReturn)
		if statusToReturn == http.StatusCreated {
			_, _ = w.Write([]byte(`{"id":9001,"name":"multica/garden-guard","head_sha":"abc1234","status":"completed","conclusion":"failure"}`))
			return
		}
		_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration: secret-body-leak"}`))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	req := CheckRunRequest{
		Name:       "multica/garden-guard",
		HeadSHA:    "abc1234",
		Status:     "completed",
		Conclusion: "failure",
		ExternalID: "multica-garden-guard:acme/widget#107",
		Output: &CheckRunOutput{
			Title:   "PR title check failed",
			Summary: "Add [squash] or [merge] to the PR title.",
		},
	}

	if err := c.CreateCheckRun(context.Background(), 42, "acme", "widget", req); err != nil {
		t.Fatalf("CreateCheckRun: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/repos/acme/widget/check-runs" {
		t.Fatalf("request = %s %s, want POST /repos/acme/widget/check-runs", gotMethod, gotPath)
	}
	if gotAuth != "Bearer ghs_check_secret" {
		t.Fatalf("Authorization = %q, want bearer installation token", gotAuth)
	}
	if gotReq.Name != "multica/garden-guard" || gotReq.Conclusion != "failure" {
		t.Fatalf("unexpected request payload: %+v", gotReq)
	}

	for _, code := range []int{http.StatusForbidden, http.StatusUnauthorized} {
		statusToReturn = code
		err := c.CreateCheckRun(context.Background(), 42, "acme", "widget", req)
		if !errors.Is(err, ErrCheckRunWriteDenied) {
			t.Fatalf("%d error = %v, want ErrCheckRunWriteDenied", code, err)
		}
		if strings.Contains(err.Error(), "ghs_check_secret") || strings.Contains(err.Error(), "secret-body-leak") {
			t.Fatalf("error leaked secret/body: %v", err)
		}
	}
}

func TestCreateCheckRun_RateLimitMalformedScopeAndInstallationIsolation(t *testing.T) {
	var mu sync.Mutex
	seenAuthByRepo := map[string]string{}
	mode := "ok"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/app/installations/42/access_tokens") {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_inst_42","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`))
			return
		}
		if strings.Contains(r.URL.Path, "/app/installations/99/access_tokens") {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_inst_99","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`))
			return
		}
		mu.Lock()
		seenAuthByRepo[r.URL.Path] = r.Header.Get("Authorization")
		m := mode
		mu.Unlock()
		switch m {
		case "ratelimit":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "12")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		case "malformed":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":0}`))
		case "servererr":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`bad gateway`))
		default:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":101}`))
		}
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	baseReq := CheckRunRequest{Name: "multica/garden-guard", HeadSHA: "deadbeef", Conclusion: "success"}

	// Scope validation fails closed without calling GitHub.
	var nilClient *Client
	if err := nilClient.CreateCheckRun(context.Background(), 42, "acme", "widget", baseReq); err == nil {
		t.Fatal("nil client unexpectedly succeeded")
	}
	for _, tc := range []struct {
		id         int64
		owner, rep string
		sha, name  string
	}{
		{0, "acme", "widget", "deadbeef", "multica/garden-guard"},
		{42, "../evil", "widget", "deadbeef", "multica/garden-guard"},
		{42, "acme", "a/b", "deadbeef", "multica/garden-guard"},
		{42, "acme", "widget", "", "multica/garden-guard"},
		{42, "acme", "widget", "deadbeef", "  "},
	} {
		err := c.CreateCheckRun(context.Background(), tc.id, tc.owner, tc.rep, CheckRunRequest{Name: tc.name, HeadSHA: tc.sha})
		if err == nil {
			t.Fatalf("scope %+v unexpectedly succeeded", tc)
		}
	}

	// Installation isolation: separate installations mint and use distinct tokens.
	if err := c.CreateCheckRun(context.Background(), 42, "org-a", "repo-a", baseReq); err != nil {
		t.Fatalf("inst 42: %v", err)
	}
	if err := c.CreateCheckRun(context.Background(), 99, "org-b", "repo-b", baseReq); err != nil {
		t.Fatalf("inst 99: %v", err)
	}
	if seenAuthByRepo["/repos/org-a/repo-a/check-runs"] != "Bearer ghs_inst_42" ||
		seenAuthByRepo["/repos/org-b/repo-b/check-runs"] != "Bearer ghs_inst_99" {
		t.Fatalf("installation token mismatch: %+v", seenAuthByRepo)
	}

	// Rate limit 403 maps to *RateLimitError, not ErrCheckRunWriteDenied.
	mode = "ratelimit"
	err := c.CreateCheckRun(context.Background(), 42, "org-a", "repo-a", baseReq)
	var rl *RateLimitError
	if !errors.As(err, &rl) || errors.Is(err, ErrCheckRunWriteDenied) {
		t.Fatalf("rate limit error = %v, want *RateLimitError", err)
	}

	// Malformed 201 and 502 fail closed (no false green).
	for _, m := range []string{"malformed", "servererr"} {
		mode = m
		if err := c.CreateCheckRun(context.Background(), 42, "org-a", "repo-a", baseReq); err == nil {
			t.Fatalf("mode %q unexpectedly succeeded", m)
		}
	}
}
