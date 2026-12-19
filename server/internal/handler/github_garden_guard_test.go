package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/garden"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type stubWrite struct {
	method         string
	checkRunID     int64
	installationID int64
	req            ghsnapshot.CheckRunRequest
}

type stubGardenClient struct {
	mu      sync.Mutex
	enabled bool
	err     error
	nextID  int64
	prs     map[string]ghsnapshot.PullRequestHead
	runs    map[string]ghsnapshot.CheckRunRequest
	writes  []stubWrite
}

func newStubGardenClient() *stubGardenClient {
	return &stubGardenClient{
		enabled: true,
		prs:     map[string]ghsnapshot.PullRequestHead{},
		runs:    map[string]ghsnapshot.CheckRunRequest{},
	}
}

func (s *stubGardenClient) Enabled() bool { return s.enabled }

func (s *stubGardenClient) setPR(instID int64, owner, repo string, number int32, head ghsnapshot.PullRequestHead) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prs[fmt.Sprintf("%d:%s/%s#%d", instID, owner, repo, number)] = head
}

func (s *stubGardenClient) GetPullRequestHead(_ context.Context, installationID int64, owner, repo string, number int32) (ghsnapshot.PullRequestHead, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	head, ok := s.prs[fmt.Sprintf("%d:%s/%s#%d", installationID, owner, repo, number)]
	if !ok {
		return ghsnapshot.PullRequestHead{}, errors.New("pr not found")
	}
	return head, nil
}

func (s *stubGardenClient) UpsertCheckRun(_ context.Context, installationID int64, owner, repo string, req ghsnapshot.CheckRunRequest) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return false, s.err
	}
	if req.Status == "" {
		req.Status = "completed"
	}
	key := fmt.Sprintf("%d:%s/%s@%s:%s:%s", installationID, owner, repo, req.HeadSHA, req.Name, req.ExternalID)
	existing, exists := s.runs[key]
	if exists && existing.Status == req.Status && existing.Conclusion == req.Conclusion &&
		existing.ExternalID == req.ExternalID &&
		(req.Output == nil || (existing.Output != nil && *existing.Output == *req.Output)) {
		return false, nil
	}
	method := "POST"
	if exists {
		method = "PATCH"
		req.ID = existing.ID
	} else {
		s.nextID++
		req.ID = s.nextID
	}
	s.runs[key] = req
	s.writes = append(s.writes, stubWrite{method: method, checkRunID: req.ID, installationID: installationID, req: req})
	return true, nil
}

func (s *stubGardenClient) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.writes)
}

func (s *stubGardenClient) last() stubWrite {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writes[len(s.writes)-1]
}

// TestHandleGitHubWebhook_GardenGuardAuthAndDeniedWrite verifies webhook HMAC
// allow/deny and non-fatal denied check-run behavior.
func TestHandleGitHubWebhook_GardenGuardAuthAndDeniedWrite(t *testing.T) {
	t.Setenv("GITHUB_WEBHOOK_SECRET", "whsec_test_garden")
	client := newStubGardenClient()
	client.err = fmt.Errorf("%w: status 403", ghsnapshot.ErrCheckRunWriteDenied)
	client.setPR(77, "acme", "widget", 107, ghsnapshot.PullRequestHead{
		Title: "feat(layers): expand tree (APP-58)", HeadSHA: "sha107", State: "open",
	})
	h := &Handler{GardenGuard: garden.New(client)}

	// Invalid HMAC signature must be denied with 401 and zero check-run writes.
	badReq := httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader([]byte(`{"action":"opened"}`)))
	badReq.Header.Set("X-GitHub-Event", "pull_request")
	badReq.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
	rec := httptest.NewRecorder()
	h.HandleGitHubWebhook(rec, badReq)
	if rec.Code != http.StatusUnauthorized || client.count() != 0 {
		t.Fatalf("invalid sig: code=%d writes=%d, want 401 and 0", rec.Code, client.count())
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
	if rec.Code != http.StatusOK || client.count() != 0 {
		t.Fatalf("ping: code=%d writes=%d, want 200 and 0", rec.Code, client.count())
	}

	// Denied check-run write returns OutcomeDenied cleanly without panicking.
	out, err := h.GardenGuard.HandlePullRequest(context.Background(), garden.PullRequestEvent{
		Action: "opened", InstallationID: 77, RepoOwner: "acme", RepoName: "widget", PRNumber: 107,
		Title: "feat(layers): expand tree (APP-58)", HeadSHA: "sha107",
	})
	if out != garden.OutcomeDenied || !errors.Is(err, ghsnapshot.ErrCheckRunWriteDenied) {
		t.Fatalf("denied guard: out=%q err=%v", out, err)
	}
}

// TestWebhook_PullRequest_GardenGuardLifecycle verifies end-to-end PostgreSQL-backed
// webhook wiring: unbound installation, disabled/isolated workspace gating, PR #107
// fail→pass PATCH reuse, restart redelivery dedupe, equal-timestamp stale protection,
// separate POST on new head, and preserved mirroring on denied 403 write.
func TestWebhook_PullRequest_GardenGuardLifecycle(t *testing.T) {
	if testHandler == nil {
		t.Skip("handler test fixture not initialized (no DB?)")
	}
	ctx := context.Background()
	const secret = "whsec_garden_lifecycle"
	_, installationID := setupPRTestIssue(t, ctx, secret)

	// Create a second isolated workspace with github_enabled=false and its own unique installation.
	suffix := uuid.NewString()[:8]
	instDisabled := int64(44556677) + int64(time.Now().UnixNano()%1000000)
	wsDisabled, err := testHandler.Queries.CreateWorkspace(ctx, db.CreateWorkspaceParams{
		Name: "garden-guard-disabled-" + suffix, Slug: "garden-guard-disabled-" + suffix, IssuePrefix: "GGD",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace disabled: %v", err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE workspace SET settings = COALESCE(settings, '{}'::jsonb) || '{"github_enabled": false}'::jsonb WHERE id = $1`, wsDisabled.ID); err != nil {
		t.Fatalf("disable github on wsDisabled: %v", err)
	}
	if _, err := testHandler.Queries.CreateGitHubInstallation(ctx, db.CreateGitHubInstallationParams{
		WorkspaceID: wsDisabled.ID, InstallationID: instDisabled, AccountLogin: "disabled-acct-" + suffix, AccountType: "User",
	}); err != nil {
		t.Fatalf("CreateGitHubInstallation disabled: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(ctx, `DELETE FROM github_pull_request WHERE workspace_id = $1`, wsDisabled.ID)
		testPool.Exec(ctx, `DELETE FROM github_installation WHERE workspace_id = $1`, wsDisabled.ID)
		testPool.Exec(ctx, `DELETE FROM workspace WHERE id = $1`, wsDisabled.ID)
	})

	client := newStubGardenClient()
	prevGuard := testHandler.GardenGuard
	testHandler.GardenGuard = garden.New(client)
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

	// 1. Unbound installation is ignored (0 writes).
	send("del-unbound", "opened", installationID+9999, "feat: unbound (APP-58)", "sha0", "2026-12-18T15:00:00Z")
	if client.count() != 0 {
		t.Fatalf("unbound installation wrote %d check runs, want 0", client.count())
	}

	// 2. Disabled second workspace mirrors PR row cleanly but triggers 0 check-run writes.
	client.setPR(instDisabled, "acme", "widget", 107, ghsnapshot.PullRequestHead{
		Title: "feat(layers): disabled ws (APP-58)", HeadSHA: "sha-dis", State: "open",
	})
	send("del-disabled-ws", "opened", instDisabled, "feat(layers): disabled ws (APP-58)", "sha-dis", "2026-12-18T15:00:30Z")
	if client.count() != 0 {
		t.Fatalf("disabled workspace wrote %d check runs, want 0", client.count())
	}
	if prDis, err := testHandler.Queries.GetGitHubPullRequest(ctx, db.GetGitHubPullRequestParams{
		WorkspaceID: wsDisabled.ID, RepoOwner: "acme", RepoName: "widget", PrNumber: 107,
	}); err != nil || prDis.HeadSha != "sha-dis" {
		t.Fatalf("disabled workspace PR mirror missing: pr=%+v err=%v", prDis, err)
	}

	// 2b. Default deployment (MULTICA_GARDEN_GUARD_ENABLED unset) mirrors the PR
	// in an eligible workspace but writes no check run: the guard is opt-in.
	t.Setenv("MULTICA_GARDEN_GUARD_ENABLED", "")
	os.Unsetenv("MULTICA_GARDEN_GUARD_ENABLED")
	testHandler.GardenGuard = garden.NewFromEnv(client)
	client.setPR(installationID, "acme", "widget", 107, ghsnapshot.PullRequestHead{
		Title: "wip: default off", HeadSHA: "sha-off", State: "open",
	})
	send("del-default-off", "opened", installationID, "wip: default off", "sha-off", "2026-12-18T15:00:45Z")
	if client.count() != 0 {
		t.Fatalf("guard without opt-in wrote %d check runs, want 0", client.count())
	}
	if prOff, err := testHandler.Queries.GetGitHubPullRequest(ctx, db.GetGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), RepoOwner: "acme", RepoName: "widget", PrNumber: 107,
	}); err != nil || prOff.HeadSha != "sha-off" {
		t.Fatalf("default-off guard broke PR mirroring: pr=%+v err=%v", prOff, err)
	}

	// 3. Explicit opt-in. PR #107 opened without [squash]/[merge] -> POST check run #1 (failure).
	t.Setenv("MULTICA_GARDEN_GUARD_ENABLED", "true")
	testHandler.GardenGuard = garden.NewFromEnv(client)
	client.setPR(installationID, "acme", "widget", 107, ghsnapshot.PullRequestHead{
		Title: "feat(layers): expand tree (APP-58)", HeadSHA: "sha1", State: "open",
	})
	send("del-open", "opened", installationID, "feat(layers): expand tree (APP-58)", "sha1", "2026-12-18T15:01:00Z")
	if client.count() != 1 || client.last().method != "POST" || client.last().req.Conclusion != "failure" {
		t.Fatalf("opened: count=%d last=%+v", client.count(), client.last())
	}
	sha1CheckID := client.last().checkRunID

	// 4. Process restart + duplicate delivery -> 0 extra writes (1 write total).
	testHandler.GardenGuard = garden.New(client)
	send("del-open-retry", "opened", installationID, "feat(layers): expand tree (APP-58)", "sha1", "2026-12-18T15:01:00Z")
	if client.count() != 1 {
		t.Fatalf("post-restart duplicate wrote %d check runs, want 1", client.count())
	}

	// 5. Same-head edit adding [squash] -> PATCH reusing sha1CheckID to success.
	client.setPR(installationID, "acme", "widget", 107, ghsnapshot.PullRequestHead{
		Title: "feat(layers): expand tree (APP-58) [squash]", HeadSHA: "sha1", State: "open",
	})
	send("del-edit", "edited", installationID, "feat(layers): expand tree (APP-58) [squash]", "sha1", "2026-12-18T15:02:00Z")
	if client.count() != 2 || client.last().method != "PATCH" || client.last().checkRunID != sha1CheckID || client.last().req.Conclusion != "success" {
		t.Fatalf("edited: count=%d last=%+v", client.count(), client.last())
	}

	// 6. Reordered labeled (newer 15:03:01Z) before invalidating edited (15:03:00Z):
	// labeled advances mirror timestamp without writing; older edited MUST NOT roll
	// back the mirror yet MUST recheck live PR and PATCH check 1 to failure.
	client.setPR(installationID, "acme", "widget", 107, ghsnapshot.PullRequestHead{
		Title: "wip: missing markers", HeadSHA: "sha1", State: "open",
	})
	send("del-label", "labeled", installationID, "wip: missing markers", "sha1", "2026-12-18T15:03:01Z")
	if client.count() != 2 {
		t.Fatalf("labeled should not write check runs, got count=%d", client.count())
	}
	send("del-tie-bad", "edited", installationID, "wip: missing markers", "sha1", "2026-12-18T15:03:00Z")
	if client.count() != 3 || client.last().method != "PATCH" || client.last().checkRunID != sha1CheckID || client.last().req.Conclusion != "failure" {
		t.Fatalf("reordered edited after labeled: count=%d last=%+v", client.count(), client.last())
	}
	prAfterReordered, err := testHandler.Queries.GetGitHubPullRequest(ctx, db.GetGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), RepoOwner: "acme", RepoName: "widget", PrNumber: 107,
	})
	wantMirrorTS := time.Date(2026, 12, 18, 15, 3, 1, 0, time.UTC)
	if err != nil || !prAfterReordered.PrUpdatedAt.Time.UTC().Equal(wantMirrorTS) {
		t.Fatalf("mirror timestamp rolled back: got=%v want=%v err=%v", prAfterReordered.PrUpdatedAt.Time.UTC(), wantMirrorTS, err)
	}
	// Delayed valid opened at same timestamp MUST NOT overwrite failure (no false green).
	send("del-tie-stale-good", "opened", installationID, "feat(layers): expand tree (APP-58) [squash]", "sha1", "2026-12-18T15:03:00Z")
	if client.count() != 3 {
		t.Fatalf("equal-timestamp stale valid event wrote %d check runs, want 3", client.count())
	}
	// Later title correction on sha1 reuses the same check run ID (PATCH -> success).
	client.setPR(installationID, "acme", "widget", 107, ghsnapshot.PullRequestHead{
		Title: "feat(layers): expand tree (APP-58) [squash]", HeadSHA: "sha1", State: "open",
	})
	send("del-recover-edit", "edited", installationID, "feat(layers): expand tree (APP-58) [squash]", "sha1", "2026-12-18T15:03:02Z")
	if client.count() != 4 || client.last().method != "PATCH" || client.last().checkRunID != sha1CheckID || client.last().req.Conclusion != "success" {
		t.Fatalf("recovery edit: count=%d last=%+v", client.count(), client.last())
	}

	// 7. New head synchronize -> POST separate check run ID on sha2.
	client.setPR(installationID, "acme", "widget", 107, ghsnapshot.PullRequestHead{
		Title: "feat(layers): expand tree (APP-58) [squash]", HeadSHA: "sha2", State: "open",
	})
	send("del-sync-sha2", "synchronize", installationID, "feat(layers): expand tree (APP-58) [squash]", "sha2", "2026-12-18T15:04:00Z")
	if client.count() != 5 || client.last().method != "POST" || client.last().checkRunID == sha1CheckID || client.last().req.HeadSHA != "sha2" {
		t.Fatalf("new head sync: count=%d last=%+v", client.count(), client.last())
	}

	// 8. Denied 403 write on new head sha3 still returns 202 and updates the mirrored PR row.
	client.setPR(installationID, "acme", "widget", 107, ghsnapshot.PullRequestHead{
		Title: "feat(layers): expand tree (APP-58) [squash]", HeadSHA: "sha3", State: "open",
	})
	client.err = fmt.Errorf("%w: status 403", ghsnapshot.ErrCheckRunWriteDenied)
	send("del-sync-denied", "synchronize", installationID, "feat(layers): expand tree (APP-58) [squash]", "sha3", "2026-12-18T15:05:00Z")
	pr, err := testHandler.Queries.GetGitHubPullRequest(ctx, db.GetGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), RepoOwner: "acme", RepoName: "widget", PrNumber: 107,
	})
	if err != nil || pr.HeadSha != "sha3" {
		t.Fatalf("denied write broke PR mirroring: pr=%+v err=%v", pr, err)
	}
}
