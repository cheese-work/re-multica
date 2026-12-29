package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
)

func newCLIEnrollmentTestRouter(t *testing.T, flag string) http.Handler {
	t.Helper()
	t.Setenv("MULTICA_RUNTIME_ENROLLMENT_ENABLED", flag)
	t.Setenv("REDIS_URL", "")
	return NewRouter(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil)
}

func postCLIEnrollment(t *testing.T, router http.Handler, path, token string, body map[string]string, want int) map[string]string {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("%s got status %d, want %d", path, w.Code, want)
	}
	if want >= 400 {
		return nil
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s response is missing no-store", path)
	}
	var response map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("%s decode response: %v", path, err)
	}
	return response
}

func TestCLIEnrollmentDecision(t *testing.T) {
	for _, flag := range []string{"", "true"} {
		t.Run("flag="+flag, func(t *testing.T) {
			router := newCLIEnrollmentTestRouter(t, flag)
			start := "/auth/cli-login/enrollment/start"
			poll := "/auth/cli-login/enrollment/poll"
			approval := "/api/workspaces/" + testWorkspaceID + "/cli-login-code/enrollment/"
			if flag == "" {
				for _, route := range []string{start, poll, approval + "inspect", approval + "decide"} {
					postCLIEnrollment(t, router, route, testToken, nil, http.StatusNotFound)
				}
				return
			}
			for _, decision := range []string{"denied", "approved"} {
				created := postCLIEnrollment(t, router, start, "", map[string]string{
					"workspace_id": testWorkspaceID, "host_label": "build-host",
				}, http.StatusCreated)
				if len(created) != 3 || len(created["match_code"]) != 8 || len(created["device_secret"]) < 40 || created["request_id"] == "" {
					t.Fatal("missing enrollment request ID or codes")
				}
				t.Cleanup(func() { deleteCLIEnrollmentFixture(t, created["request_id"]) })
				request := map[string]string{"request_id": created["request_id"]}
				view := postCLIEnrollment(t, router, approval+"inspect", testToken, request, http.StatusOK)
				if view["match_code"] != created["match_code"] || view["host_label"] != "build-host" || view["device_secret"] != "" {
					t.Fatal("approval view did not match the device or exposed its secret")
				}
				device := map[string]string{"device_secret": created["device_secret"]}
				if state := postCLIEnrollment(t, router, poll, "", device, http.StatusOK)["status"]; state != "pending" {
					t.Fatalf("got %q, want pending", state)
				}
				request["match_code"], request["decision"] = created["match_code"], decision
				postCLIEnrollment(t, router, approval+"decide", testToken, request, http.StatusOK)
				if state := postCLIEnrollment(t, router, poll, "", device, http.StatusOK)["status"]; state != decision {
					t.Fatalf("got %q, want %q", state, decision)
				}
				postCLIEnrollment(t, router, approval+"decide", testToken, request, http.StatusConflict)
			}
		})
	}
}

func TestCLIEnrollmentRefusals(t *testing.T) {
	router := newCLIEnrollmentTestRouter(t, "true")
	ctx := context.Background()
	otherWorkspace := createRuntimeGCFixtureWorkspace(t, ctx, "enrollment")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := testPool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')", otherWorkspace, testUserID)
	t.Cleanup(func() {
		exec("DELETE FROM member WHERE workspace_id = $1", otherWorkspace)
	})
	memberID := createWorkspaceMember(t, "enrollment")
	exec("UPDATE member SET role = 'member' WHERE user_id = $1 AND workspace_id = $2", memberID, testWorkspaceID)
	var memberEmail string
	if err := testPool.QueryRow(ctx, `SELECT email FROM "user" WHERE id = $1`, memberID).Scan(&memberEmail); err != nil {
		t.Fatal(err)
	}
	memberToken, err := generateTestJWT(memberID, memberEmail, "Enrollment Member")
	if err != nil {
		t.Fatal(err)
	}

	start := "/auth/cli-login/enrollment/start"
	poll := "/auth/cli-login/enrollment/poll"
	approval := "/api/workspaces/" + testWorkspaceID + "/cli-login-code/enrollment/"
	wrongWorkspace := "/api/workspaces/" + otherWorkspace + "/cli-login-code/enrollment/"
	created := postCLIEnrollment(t, router, start, "", map[string]string{
		"workspace_id": testWorkspaceID, "host_label": "refusal-test",
	}, http.StatusCreated)
	t.Cleanup(func() { exec("DELETE FROM cli_enrollment WHERE id = $1", created["request_id"]) })
	var secretHash string
	if err := testPool.QueryRow(ctx, "SELECT secret_hash FROM cli_enrollment WHERE id = $1",
		created["request_id"]).Scan(&secretHash); err != nil {
		t.Fatal(err)
	}
	if secretHash != auth.HashToken(created["device_secret"]) {
		t.Fatal("device secret must be stored as a digest")
	}
	request := map[string]string{
		"request_id": created["request_id"], "match_code": created["match_code"], "decision": "approved",
	}
	for _, action := range []string{"inspect", "decide"} {
		postCLIEnrollment(t, router, approval+action, "", request, http.StatusUnauthorized)
		postCLIEnrollment(t, router, approval+action, memberToken, request, http.StatusForbidden)
		postCLIEnrollment(t, router, approval+action,
			mintScopedPATDirect(t, testUserID, []string{auth.PATScopeFull}, ""), request, http.StatusForbidden)
	}
	postCLIEnrollment(t, router, wrongWorkspace+"inspect", testToken, request, http.StatusNotFound)
	postCLIEnrollment(t, router, wrongWorkspace+"decide", testToken, request, http.StatusConflict)
	postCLIEnrollment(t, router, poll, "", map[string]string{"device_secret": "wrong"}, http.StatusNotFound)
	request["match_code"] = "WRONG"
	postCLIEnrollment(t, router, approval+"decide", testToken, request, http.StatusConflict)
	request["match_code"] = created["match_code"]

	device := map[string]string{"device_secret": created["device_secret"]}
	if state := postCLIEnrollment(t, router, poll, "", device, http.StatusOK)["status"]; state != "pending" {
		t.Fatalf("rejections changed status to %q", state)
	}
	exec("UPDATE cli_enrollment SET expires_at = now() WHERE id = $1", created["request_id"])
	postCLIEnrollment(t, router, approval+"inspect", testToken, request, http.StatusNotFound)
	postCLIEnrollment(t, router, approval+"decide", testToken, request, http.StatusConflict)
	if state := postCLIEnrollment(t, router, poll, "", device, http.StatusOK)["status"]; state != "expired" {
		t.Fatalf("got %q, want expired", state)
	}
}

func TestCLIEnrollmentRateLimit(t *testing.T) {
	t.Setenv("RATE_LIMIT_AUTH", "1")
	t.Setenv("RATE_LIMIT_AUTH_VERIFY", "1")
	router := newCLIEnrollmentTestRouter(t, "true")
	const start = "/auth/cli-login/enrollment/start"
	payload := map[string]string{"workspace_id": testWorkspaceID, "host_label": "rate-limit-test"}
	created := postCLIEnrollment(t, router, start, "", payload, http.StatusCreated)
	t.Cleanup(func() { deleteCLIEnrollmentFixture(t, created["request_id"]) })
	postCLIEnrollment(t, router, start, "", payload, http.StatusTooManyRequests)

	inspect := "/api/workspaces/" + testWorkspaceID + "/cli-login-code/enrollment/inspect"
	request := map[string]string{"request_id": created["request_id"]}
	postCLIEnrollment(t, router, inspect, testToken, request, http.StatusOK)
	postCLIEnrollment(t, router, inspect, testToken, request, http.StatusTooManyRequests)

	const poll = "/auth/cli-login/enrollment/poll"
	device := map[string]string{"device_secret": created["device_secret"]}
	for range 60 {
		postCLIEnrollment(t, router, poll, "", device, http.StatusOK)
	}
	postCLIEnrollment(t, router, poll, "", device, http.StatusTooManyRequests)
}

func deleteCLIEnrollmentFixture(t *testing.T, id string) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(), "DELETE FROM cli_enrollment WHERE id = $1", id); err != nil {
		t.Error(err)
	}
}
