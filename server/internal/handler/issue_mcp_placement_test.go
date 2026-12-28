package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/publicmcp"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestMCPCreateIssuePlacement(t *testing.T) {
	project := dbfx.Project(t, "MCP placement")
	for _, tc := range []struct {
		name   string
		fields map[string]any
		want   int
	}{
		{"omitted", nil, 400},
		{"null", map[string]any{"project_id": nil}, 201},
		{"project", map[string]any{"project_id": project}, 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := 0
			svc := publicmcp.New(publicmcp.Config{Backend: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/workspaces" {
					_ = json.NewEncoder(w).Encode([]map[string]any{{"id": testWorkspaceID, "slug": "handler-tests", "name": "Handler tests"}})
					return
				}
				if r.URL.Path != "/api/issues" {
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				rec := httptest.NewRecorder()
				testHandler.CreateIssue(rec, r)
				status = rec.Code
				if rec.Code == http.StatusCreated {
					var created IssueResponse
					if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
						t.Fatal(err)
					}
					dbfx.Cleanup(t, testutil.DeleteIssueByID, created.ID)
				}
				for k, v := range rec.Header() {
					w.Header()[k] = v
				}
				w.WriteHeader(rec.Code)
				_, _ = w.Write(rec.Body.Bytes())
			})})
			args := map[string]any{"title": "MCP placement " + tc.name, "workspace": testWorkspaceID}
			for k, v := range tc.fields {
				args[k] = v
			}
			r := newRequest(http.MethodPost, "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "create_issue", "arguments": args}})
			r = r.WithContext(middleware.WithPersonalAccessToken(r.Context(), middleware.PATAuth{UserID: testUserID, Scopes: []string{auth.PATScopeMCPRead, auth.PATScopeMCPWrite}}))
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, r)
			if status != tc.want {
				t.Fatalf("create status %d, want %d: %s", status, tc.want, rec.Body.String())
			}
		})
	}
}
