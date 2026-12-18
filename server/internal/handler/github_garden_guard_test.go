package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/garden"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type stubGardenWriter struct {
	mu      sync.Mutex
	enabled bool
	err     error
	calls   []ghsnapshot.CheckRunRequest
}

func (s *stubGardenWriter) Enabled() bool { return s.enabled }

func (s *stubGardenWriter) CreateCheckRun(_ context.Context, _ int64, _, _ string, req ghsnapshot.CheckRunRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, req)
	return s.err
}

func (s *stubGardenWriter) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *stubGardenWriter) last() ghsnapshot.CheckRunRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[len(s.calls)-1]
}

// TestHandleGitHubWebhook_GardenGuardAuthAndDeniedWrite runs without a database
// to prove webhook HMAC allow/deny and non-fatal denied check-run handling.
func TestHandleGitHubWebhook_GardenGuardAuthAndDeniedWrite(t *testing.T) {
	t.Setenv("GITHUB_WEBHOOK_SECRET", "whsec_test_garden")
	writer := &stubGardenWriter{enabled: true, err: fmt.Errorf("%w: status 403", ghsnapshot.ErrCheckRunWriteDenied)}
	h := &Handler{GardenGuard: garden.New(writer)}

	// Invalid HMAC signature must be denied with 401 and zero check-run writes.
	badReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader([]byte(`{"action":"opened"}`)))
	badReq.Header.Set("X-GitHub-Event", "pull_request")
	badReq.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
	rec := httptest.NewRecorder()
	h.HandleGitHubWebhook(rec, badReq)
	if rec.Code != http.StatusUnauthorized || writer.count() != 0 {
		t.Fatalf("invalid sig: code=%d calls=%d, want 401 and 0", rec.Code, writer.count())
	}

	// Valid HMAC signature on ping is allowed (200) without triggering guard.
	pingBody := []byte(`{"zen":"keep it lean"}`)
	mac := hmac.New(sha256.New, []byte("whsec_test_garden"))
	mac.Write(pingBody)
	pingReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader(pingBody))
	pingReq.Header.Set("X-GitHub-Event", "ping")
	pingReq.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	rec = httptest.NewRecorder()
	h.HandleGitHubWebhook(rec, pingReq)
	if rec.Code != http.StatusOK || writer.count() != 0 {
		t.Fatalf("ping: code=%d calls=%d, want 200 and 0", rec.Code, writer.count())
	}

	// Denied check-run write is logged and never panics.
	var payload ghPullRequestPayload
	payload.Action = "opened"
	payload.Installation.ID = 77
	payload.Repository.Owner.Login = "acme"
	payload.Repository.Name = "widget"
	payload.PullRequest.Number = 107
	payload.PullRequest.Title = "feat(layers): expand tree (APP-58)"
	payload.PullRequest.Head.SHA = "sha107"
	payload.PullRequest.UpdatedAt = "2026-12-18T15:00:00Z"
	h.reportGardenGuard(context.Background(), "del-denied", &payload)
	if writer.count() != 1 || writer.last().Conclusion != "failure" {
		t.Fatalf("denied report: calls=%d", writer.count())
	}
}

// TestWebhook_PullRequest_GardenGuardLifecycle verifies end-to-end webhook
// wiring against PostgreSQL: installation scope, workspace github_enabled gate,
// PR #107 fail→pass on title edit, duplicate delivery, stale redelivery, and
// preserved webhook behavior when Check Run write is denied.
func TestWebhook_PullRequest_GardenGuardLifecycle(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	ctx := context.Background()
	const secret = "whsec_garden_lifecycle"
	_, installationID := setupPRTestIssue(t, ctx, secret)

	writer := &stubGardenWriter{enabled: true}
	prevGuard := testHandler.GardenGuard
	testHandler.GardenGuard = garden.New(writer)
	t.Cleanup(func() { testHandler.GardenGuard = prevGuard })

	send := func(deliveryID, action string, instID int64, title, sha, updatedAt string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"action": action,
			"pull_request": map[string]any{
				"number":     107,
				"html_url":   "https://github.com/acme/widget/pull/107",
				"title":      title,
				"state":      "open",
				"created_at": "2026-12-18T14:59:00Z",
				"updated_at": updatedAt,
				"head":       map[string]any{"ref": "feat/layers", "sha": sha},
				"user":       map[string]any{"login": "alice"},
			},
			"repository":   map[string]any{"name": "widget", "owner": map[string]any{"login": "acme"}},
			"installation": map[string]any{"id": instID},
		})
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(raw)
		req := httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader(raw))
		req.Header.Set("X-GitHub-Event", "pull_request")
		req.Header.Set("X-GitHub-Delivery", deliveryID)
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		testutil.Call(t, testHandler.HandleGitHubWebhook, req).Want(http.StatusAccepted)
	}

	// Unbound installation is ignored (0 writes).
	send("del-unbound", "opened", installationID+9999, "feat: unbound (APP-58)", "sha0", "2026-12-18T15:00:00Z")
	if writer.count() != 0 {
		t.Fatalf("unbound installation wrote %d check runs, want 0", writer.count())
	}

	// PR #107 opened without [squash]/[merge] fails check.
	send("del-open", "opened", installationID, "feat(layers): expand tree (APP-58)", "sha1", "2026-12-18T15:01:00Z")
	if writer.count() != 1 || writer.last().Conclusion != "failure" {
		t.Fatalf("opened: count=%d last=%+v", writer.count(), writer.last())
	}

	// Duplicate delivery ID writes nothing.
	send("del-open", "opened", installationID, "feat(layers): expand tree (APP-58)", "sha1", "2026-12-18T15:01:00Z")
	if writer.count() != 1 {
		t.Fatalf("duplicate delivery wrote %d check runs, want 1", writer.count())
	}

	// Same-head title edit adding [squash] flips check to success.
	send("del-edit", "edited", installationID, "feat(layers): expand tree (APP-58) [squash]", "sha1", "2026-12-18T15:02:00Z")
	if writer.count() != 2 || writer.last().Conclusion != "success" {
		t.Fatalf("edited: count=%d last=%+v", writer.count(), writer.last())
	}

	// Stale older redelivery is ignored by both DB upsert and guard.
	send("del-stale", "opened", installationID, "feat(layers): expand tree (APP-58)", "sha0", "2026-12-18T15:00:30Z")
	if writer.count() != 2 {
		t.Fatalf("stale redelivery wrote %d check runs, want 2", writer.count())
	}

	// Denied write on new head still returns 202 and updates the mirrored PR row.
	writer.err = fmt.Errorf("%w: status 403", ghsnapshot.ErrCheckRunWriteDenied)
	send("del-sync-denied", "synchronize", installationID, "feat(layers): expand tree (APP-58) [squash]", "sha2", "2026-12-18T15:03:00Z")
	pr, err := testHandler.Queries.GetGitHubPullRequest(ctx, db.GetGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), RepoOwner: "acme", RepoName: "widget", PrNumber: 107,
	})
	if err != nil || pr.HeadSha != "sha2" {
		t.Fatalf("denied write broke PR mirroring: pr=%+v err=%v", pr, err)
	}
}
