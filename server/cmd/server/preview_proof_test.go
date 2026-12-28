package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// Someone outside the workspace can neither read nor write an issue's preview proofs.
func TestPreviewProofRoutesRequireIssueAccess(t *testing.T) {
	ctx := context.Background()
	var issue, outsider string
	if err := testPool.QueryRow(ctx, `INSERT INTO issue (workspace_id, title, creator_type, creator_id, number)
		VALUES ($1, 'proof access', 'member', $2, 990712) RETURNING id`, testWorkspaceID, testUserID).Scan(&issue); err != nil {
		t.Fatalf("issue: %v", err)
	}
	if err := testPool.QueryRow(ctx, `INSERT INTO "user" (name, email) VALUES ('outsider', 'proof-outsider@example.test') RETURNING id`).Scan(&outsider); err != nil {
		t.Fatalf("user: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM issue WHERE id = $1`, issue)
		testPool.Exec(context.Background(), `DELETE FROM "user" WHERE id = $1`, outsider)
	})
	token, err := generateTestJWT(outsider, "proof-outsider@example.test", "outsider")
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	path := "/api/issues/" + issue + "/preview-proofs?workspace_id=" + testWorkspaceID
	call := func(method, bearer string) int {
		req, err := http.NewRequest(method, testServer.URL+path, strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if got := call(method, token); got != http.StatusNotFound && got != http.StatusForbidden {
			t.Errorf("outsider %s = %d, want 403 or 404", method, got)
		}
	}
	if got := call(http.MethodGet, testToken); got != http.StatusOK {
		t.Errorf("member GET = %d, want 200", got)
	}
}
