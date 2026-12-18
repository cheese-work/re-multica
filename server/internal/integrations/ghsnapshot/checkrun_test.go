package ghsnapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestUpsertCheckRun_PostSkipPatchNewHeadAndDenied(t *testing.T) {
	var mu sync.Mutex
	var nextID int64 = 9000
	storedBySHA := map[string][]CheckRunRequest{}
	var writeMethods, writePaths []string
	var writePayloads []map[string]any
	var lastAuth string
	denyStatus := 0
	denyGET := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/access_tokens") {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_check_secret","expires_at":"` +
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		lastAuth = r.Header.Get("Authorization")
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/check-runs") {
			if denyGET && denyStatus > 0 {
				w.WriteHeader(denyStatus)
				_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration: secret-body-leak"}`))
				return
			}
			parts := strings.Split(r.URL.Path, "/")
			sha := parts[len(parts)-2]
			runs := storedBySHA[sha]
			if runs == nil {
				runs = []CheckRunRequest{}
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": runs})
			return
		}
		if denyStatus > 0 {
			w.WriteHeader(denyStatus)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration: secret-body-leak"}`))
			return
		}
		var rawPayload map[string]any
		var req CheckRunRequest
		decBytes := []byte{}
		if b, err := json.Marshal(rawPayload); err == nil {
			_ = b
		}
		_ = json.NewDecoder(r.Body).Decode(&rawPayload)
		decBytes, _ = json.Marshal(rawPayload)
		_ = json.Unmarshal(decBytes, &req)
		writeMethods = append(writeMethods, r.Method)
		writePaths = append(writePaths, r.URL.Path)
		writePayloads = append(writePayloads, rawPayload)

		if r.Method == http.MethodPost {
			nextID++
			req.ID = nextID
			storedBySHA[req.HeadSHA] = append(storedBySHA[req.HeadSHA], req)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(req)
			return
		}
		if r.Method == http.MethodPatch {
			for sha, runs := range storedBySHA {
				for i := range runs {
					if fmt.Sprintf("/repos/acme/widget/check-runs/%d", runs[i].ID) == r.URL.Path {
						req.ID = runs[i].ID
						req.HeadSHA = sha
						runs[i] = req
						storedBySHA[sha] = runs
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(req)
						return
					}
				}
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	failReq := CheckRunRequest{
		Name:       "multica/garden-guard",
		HeadSHA:    "sha1",
		Status:     "completed",
		Conclusion: "failure",
		ExternalID: "multica-garden-guard:acme/widget#107",
		Output:     &CheckRunOutput{Title: "PR title check failed", Summary: "Add [squash] or [merge]."},
	}

	// 1. First write on sha1 -> POST check run 9001.
	written, err := c.UpsertCheckRun(context.Background(), 42, "acme", "widget", failReq)
	if err != nil || !written {
		t.Fatalf("first upsert: written=%v err=%v", written, err)
	}
	if lastAuth != "Bearer ghs_check_secret" || len(writeMethods) != 1 || writeMethods[0] != http.MethodPost || writePaths[0] != "/repos/acme/widget/check-runs" {
		t.Fatalf("first write = %s %s auth=%q", writeMethods, writePaths, lastAuth)
	}
	if writePayloads[0]["head_sha"] != "sha1" {
		t.Fatalf("POST missing head_sha: %+v", writePayloads[0])
	}

	// 2. Identical redelivery on sha1 -> skips write (0 extra writes).
	written, err = c.UpsertCheckRun(context.Background(), 42, "acme", "widget", failReq)
	if err != nil || written || len(writeMethods) != 1 {
		t.Fatalf("duplicate upsert: written=%v err=%v writes=%d", written, err, len(writeMethods))
	}

	// 3. Same head, changed verdict -> PATCH same check run 9001 with head_sha omitted.
	passReq := failReq
	passReq.Conclusion = "success"
	passReq.Output = &CheckRunOutput{Title: "PR title check passed", Summary: "OK"}
	written, err = c.UpsertCheckRun(context.Background(), 42, "acme", "widget", passReq)
	if err != nil || !written || len(writeMethods) != 2 {
		t.Fatalf("patch upsert: written=%v err=%v writes=%d", written, err, len(writeMethods))
	}
	if writeMethods[1] != http.MethodPatch || writePaths[1] != "/repos/acme/widget/check-runs/9001" {
		t.Fatalf("second write = %s %s, want PATCH /repos/acme/widget/check-runs/9001", writeMethods[1], writePaths[1])
	}
	if _, hasSHA := writePayloads[1]["head_sha"]; hasSHA {
		t.Fatalf("PATCH must omit head_sha, got %+v", writePayloads[1])
	}

	// 4. Redelivery after PATCH -> skips write (still 2 writes total).
	written, err = c.UpsertCheckRun(context.Background(), 42, "acme", "widget", passReq)
	if err != nil || written || len(writeMethods) != 2 {
		t.Fatalf("post-patch duplicate: written=%v err=%v writes=%d", written, err, len(writeMethods))
	}

	// 5. New head sha2 -> POST separate check run 9002.
	newHeadReq := passReq
	newHeadReq.HeadSHA = "sha2"
	written, err = c.UpsertCheckRun(context.Background(), 42, "acme", "widget", newHeadReq)
	if err != nil || !written || len(writeMethods) != 3 || writeMethods[2] != http.MethodPost || writePayloads[2]["head_sha"] != "sha2" {
		t.Fatalf("new head upsert: written=%v err=%v methods=%v payloads=%+v", written, err, writeMethods, writePayloads)
	}

	// 6. Denied 403/401 on write AND on GET -> ErrCheckRunWriteDenied without secret/body leak.
	for _, tc := range []struct {
		code   int
		onGET  bool
		headSH string
	}{
		{http.StatusForbidden, false, "sha3"},
		{http.StatusUnauthorized, false, "sha3"},
		{http.StatusForbidden, true, "sha3"},
	} {
		mu.Lock()
		denyStatus, denyGET = tc.code, tc.onGET
		mu.Unlock()
		deniedReq := passReq
		deniedReq.HeadSHA = tc.headSH
		written, err = c.UpsertCheckRun(context.Background(), 42, "acme", "widget", deniedReq)
		if written || !errors.Is(err, ErrCheckRunWriteDenied) {
			t.Fatalf("denied %+v: written=%v err=%v", tc, written, err)
		}
		if strings.Contains(err.Error(), "ghs_check_secret") || strings.Contains(err.Error(), "secret-body-leak") {
			t.Fatalf("error leaked secret/body: %v", err)
		}
	}
}

func TestGetPullRequestHead_AndUpsertSafety(t *testing.T) {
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
		if strings.Contains(r.URL.Path, "/pulls/") {
			if m == "malformed_pr" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"title":"ok","state":"open","head":{"sha":""}}`))
				return
			}
			if m == "missing_pr_state" {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"title":"ok","state":"","head":{"sha":"deadbeef"}}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"title":"feat: live (APP-1) [squash]","state":"open","head":{"sha":"deadbeef"}}`))
			return
		}
		if r.Method == http.MethodGet {
			switch m {
			case "malformed_list":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`not-json`))
				return
			case "empty_object_list":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{}`))
				return
			case "null_list":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"check_runs":null}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"check_runs":[]}`))
			return
		}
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

	// GetPullRequestHead valid + malformed + invalid scope.
	head, err := c.GetPullRequestHead(context.Background(), 42, "org-a", "repo-a", 7)
	if err != nil || head.HeadSHA != "deadbeef" || head.Title != "feat: live (APP-1) [squash]" || head.State != "open" {
		t.Fatalf("GetPullRequestHead = %+v err=%v", head, err)
	}
	for _, badMode := range []string{"malformed_pr", "missing_pr_state"} {
		mu.Lock()
		mode = badMode
		mu.Unlock()
		if _, err := c.GetPullRequestHead(context.Background(), 42, "org-a", "repo-a", 7); err == nil {
			t.Fatalf("%s PR response unexpectedly succeeded", badMode)
		}
	}
	if _, err := c.GetPullRequestHead(context.Background(), 0, "org-a", "repo-a", 7); err == nil {
		t.Fatal("invalid installation unexpectedly succeeded")
	}
	mu.Lock()
	mode = "ok"
	mu.Unlock()

	// Scope validation fails closed without calling GitHub.
	var nilClient *Client
	if _, err := nilClient.UpsertCheckRun(context.Background(), 42, "acme", "widget", baseReq); err == nil {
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
		if _, err := c.UpsertCheckRun(context.Background(), tc.id, tc.owner, tc.rep, CheckRunRequest{Name: tc.name, HeadSHA: tc.sha}); err == nil {
			t.Fatalf("scope %+v unexpectedly succeeded", tc)
		}
	}

	// Installation isolation: separate installations mint and use distinct tokens.
	if written, err := c.UpsertCheckRun(context.Background(), 42, "org-a", "repo-a", baseReq); err != nil || !written {
		t.Fatalf("inst 42: written=%v err=%v", written, err)
	}
	if written, err := c.UpsertCheckRun(context.Background(), 99, "org-b", "repo-b", baseReq); err != nil || !written {
		t.Fatalf("inst 99: written=%v err=%v", written, err)
	}
	if seenAuthByRepo["/repos/org-a/repo-a/check-runs"] != "Bearer ghs_inst_42" ||
		seenAuthByRepo["/repos/org-b/repo-b/check-runs"] != "Bearer ghs_inst_99" {
		t.Fatalf("installation token mismatch: %+v", seenAuthByRepo)
	}

	// Rate limit 403 maps to *RateLimitError, not ErrCheckRunWriteDenied.
	mu.Lock()
	mode = "ratelimit"
	mu.Unlock()
	_, err = c.UpsertCheckRun(context.Background(), 42, "org-a", "repo-a", baseReq)
	var rl *RateLimitError
	if !errors.As(err, &rl) || errors.Is(err, ErrCheckRunWriteDenied) {
		t.Fatalf("rate limit error = %v, want *RateLimitError", err)
	}

	// Malformed list, absent/null check_runs list, malformed 201, and 502 fail closed (no false green).
	for _, m := range []string{"malformed_list", "empty_object_list", "null_list", "malformed", "servererr"} {
		mu.Lock()
		mode = m
		mu.Unlock()
		if _, err := c.UpsertCheckRun(context.Background(), 42, "org-a", "repo-a", baseReq); err == nil {
			t.Fatalf("mode %q unexpectedly succeeded", m)
		}
	}
}
