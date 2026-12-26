package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestCreateIssuePlacement(t *testing.T) {
	project := dbfx.Project(t, "Placement project")
	parent := dbfx.Issue(t, "Placement parent", testutil.Cols{"project_id": project})
	agent := createHandlerTestAgent(t, "placement-agent", nil)
	task := dbfx.Task(t, agent, testutil.Cols{"runtime_id": handlerTestRuntimeID(t), "context": []byte(`{"type":"quick_create","workspace_id":"` + testWorkspaceID + `"}`)})
	for _, tc := range []struct {
		name, actor string
		fields      map[string]any
		want        int
	}{
		{"token missing", "token", nil, 400},
		{"agent missing", "agent", nil, 400},
		{"empty parent", "token", map[string]any{"parent_issue_id": ""}, 400},
		{"explicit no project", "token", map[string]any{"project_id": nil}, 201},
		{"token project", "token", map[string]any{"project_id": project}, 201},
		{"agent project", "agent", map[string]any{"project_id": project}, 201},
		{"child inheritance", "token", map[string]any{"parent_issue_id": parent}, 201},
		{"human web", "human", nil, 201},
		{"quick create", "agent", map[string]any{"origin_type": "quick_create", "origin_id": task}, 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"title": tc.name}
			for k, v := range tc.fields {
				body[k] = v
			}
			r := newRequest(http.MethodPost, "/api/issues?workspace_id="+testWorkspaceID, body)
			if tc.actor == "token" {
				r = r.WithContext(middleware.WithPersonalAccessToken(r.Context(), middleware.PATAuth{UserID: testUserID}))
			}
			if tc.actor == "agent" {
				r.Header.Set("X-Actor-Source", "task_token")
				r.Header.Set("X-Agent-ID", agent)
				r.Header.Set("X-Task-ID", task)
			}
			w := httptest.NewRecorder()
			testHandler.CreateIssue(w, r)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if w.Code == http.StatusCreated {
				var created IssueResponse
				if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
					t.Fatal(err)
				}
				dbfx.Cleanup(t, testutil.DeleteIssueByID, created.ID)
			}
			if tc.want == 400 {
				for _, s := range []string{"project", "multica project list", "multica project create"} {
					if !strings.Contains(w.Body.String(), s) {
						t.Errorf("missing %q: %s", s, w.Body.String())
					}
				}
			}
		})
	}
}
