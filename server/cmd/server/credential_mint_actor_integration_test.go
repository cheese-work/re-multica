package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/auth"
)

func TestCredentialManagementRequiresSession(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	ctx := context.Background()

	var agentID string
	if err := testPool.QueryRow(ctx, `
		SELECT id::text FROM agent WHERE workspace_id = $1 ORDER BY created_at LIMIT 1
	`, testWorkspaceID).Scan(&agentID); err != nil {
		t.Fatalf("load integration-test agent: %v", err)
	}
	taskID := ensureAgentTask(t, agentID)
	matToken := mintAgentTaskToken(t, agentID, taskID, testUserID)

	// Keep a pre-existing token as the fixture for renewal and revocation.
	targetPAT, err := auth.GeneratePATToken()
	if err != nil {
		t.Fatalf("generate pat: %v", err)
	}
	var patID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO personal_access_token (user_id, name, token_hash, token_prefix)
		VALUES ($1, 'mul-8154-target', $2, $3) RETURNING id::text
	`, testUserID, auth.HashToken(targetPAT), targetPAT[:12]).Scan(&patID); err != nil {
		t.Fatalf("insert pat: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM personal_access_token WHERE user_id = $1 AND name IN ('mul-8154-target', 'mul-8154-escalation', 'mul-8154-human')`, testUserID)
		testPool.Exec(context.Background(), `DELETE FROM cli_login_code WHERE user_id = $1`, testUserID)
	})
	accountPAT := mintScopedPATDirect(t, testUserID, []string{auth.PATScopeFull}, "")
	scopedPAT := mintScopedPATDirect(t, testUserID, []string{auth.PATScopeFull}, testWorkspaceID)
	const marker = "test-login-session-config"
	t.Setenv("MULTICA_VAPID_PUBLIC_KEY", marker)
	t.Setenv("MULTICA_VAPID_PRIVATE_KEY", "test-only")
	t.Setenv("MULTICA_VAPID_SUBJECT", "mailto:test@example.test")
	countCLILoginCodes := func() int {
		var n int
		if err := testPool.QueryRow(ctx, `SELECT count(*) FROM cli_login_code WHERE user_id = $1`, testUserID).Scan(&n); err != nil {
			t.Fatalf("count cli login codes: %v", err)
		}
		return n
	}
	// RFC 7636 Appendix B challenge: a well-formed request, so only the
	// actor check can refuse it.
	cliLoginCodeBody := map[string]any{"code_challenge": "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}

	countPATs := func() int {
		var n int
		if err := testPool.QueryRow(ctx, `SELECT count(*) FROM personal_access_token WHERE user_id = $1 AND NOT revoked`, testUserID).Scan(&n); err != nil {
			t.Fatalf("count pats: %v", err)
		}
		return n
	}

	do := func(t *testing.T, method, path, bearer string, body any) *http.Response {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			if err := json.NewEncoder(&buf).Encode(body); err != nil {
				t.Fatalf("encode body: %v", err)
			}
		}
		req, err := http.NewRequest(method, testServer.URL+path, &buf)
		if err != nil {
			t.Fatalf("create request: %v", err)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor-Source", "member")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("perform request: %v", err)
		}
		return resp
	}

	before := countPATs()
	beforeCodes := countCLILoginCodes()
	for _, credential := range []struct {
		name  string
		token string
	}{
		{"task", matToken},
		{"workspace", scopedPAT},
		{"account", accountPAT},
	} {
		t.Run(credential.name, func(t *testing.T) {
			for _, endpoint := range []struct {
				name   string
				method string
				path   string
				body   any
				want   int
			}{
				{"cli token", http.MethodPost, "/api/cli-token", nil, http.StatusForbidden},
				{"login code", http.MethodPost, "/api/cli-login-code", cliLoginCodeBody, http.StatusForbidden},
				{"create token", http.MethodPost, "/api/tokens", map[string]any{"name": "mul-8154-escalation"}, http.StatusForbidden},
				{"list tokens", http.MethodGet, "/api/tokens", nil, http.StatusForbidden},
				{"revoke token", http.MethodDelete, "/api/tokens/" + patID, nil, http.StatusForbidden},
				{"push config", http.MethodGet, "/api/push/config", nil, http.StatusForbidden},
				{"code exchange", http.MethodPost, "/auth/cli-login", map[string]any{
					"code":          "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
					"code_verifier": "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk",
				}, http.StatusBadRequest},
			} {
				t.Run(endpoint.name, func(t *testing.T) {
					resp := do(t, endpoint.method, endpoint.path, credential.token, endpoint.body)
					defer resp.Body.Close()
					body, err := io.ReadAll(resp.Body)
					if err != nil {
						t.Fatal(err)
					}
					if resp.StatusCode != endpoint.want {
						t.Fatalf("status = %d, want %d", resp.StatusCode, endpoint.want)
					}
					for _, field := range []string{`"token"`, `"code"`, marker} {
						if bytes.Contains(body, []byte(field)) {
							t.Errorf("unexpected response field or value %q", field)
						}
					}
				})
			}
		})
	}
	t.Run("task renew current", func(t *testing.T) {
		resp := do(t, http.MethodPost, "/api/tokens/current/renew", matToken, nil)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", resp.StatusCode)
		}
	})
	if after := countPATs(); after != before {
		t.Fatalf("active PAT count changed %d -> %d; rejected requests must have no side effect", before, after)
	}
	if after := countCLILoginCodes(); after != beforeCodes {
		t.Fatalf("cli login code count changed %d -> %d; rejected requests must have no side effect", beforeCodes, after)
	}

	// Human credentials keep working through the same chain.
	t.Run("jwt cli-token", func(t *testing.T) {
		resp := do(t, http.MethodPost, "/api/cli-token", testToken, nil)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
	})
	t.Run("jwt cli-login-code", func(t *testing.T) {
		resp := do(t, http.MethodPost, "/api/cli-login-code", testToken, cliLoginCodeBody)
		defer resp.Body.Close()
		var code struct {
			Code string `json:"code"`
		}
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&code) != nil || code.Code == "" {
			t.Fatalf("create login code: status = %d", resp.StatusCode)
		}
		exchange := do(t, http.MethodPost, "/auth/cli-login", "", map[string]any{
			"code":          code.Code,
			"code_verifier": "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk",
		})
		defer exchange.Body.Close()
		var session struct {
			Token string `json:"token"`
		}
		if exchange.StatusCode != http.StatusOK || json.NewDecoder(exchange.Body).Decode(&session) != nil || session.Token == "" {
			t.Fatalf("exchange login code: status = %d", exchange.StatusCode)
		}
	})
	t.Run("jwt push config", func(t *testing.T) {
		resp := do(t, http.MethodGet, "/api/push/config", testToken, nil)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(marker)) {
			t.Fatalf("read push config: status = %d, error = %v", resp.StatusCode, err)
		}
	})
	t.Run("jwt create pat", func(t *testing.T) {
		resp := do(t, http.MethodPost, "/api/tokens", testToken, map[string]any{"name": "mul-8154-human"})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("status = %d, want 201", resp.StatusCode)
		}
	})
	t.Run("jwt list pats", func(t *testing.T) {
		resp := do(t, http.MethodGet, "/api/tokens", testToken, nil)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
	})
	t.Run("mul_ renew current", func(t *testing.T) {
		resp := do(t, http.MethodPost, "/api/tokens/current/renew", accountPAT, nil)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
	})
}
