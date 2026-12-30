package main

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestSkillReadCredentialParity(t *testing.T) {
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	memberEmail := "skill-member-" + uuid.NewString() + "@example.test"
	member := f.User(t, "Skill reader", memberEmail)
	f.Member(t, testWorkspaceID, member, "member")
	memberLogin, err := generateTestJWT(member, memberEmail, "Skill reader")
	if err != nil {
		t.Fatal(err)
	}
	guestEmail := "skill-guest-" + uuid.NewString() + "@example.test"
	guest := f.User(t, "Skill guest", guestEmail)
	f.Member(t, testWorkspaceID, guest, "guest")
	guestLogin, err := generateTestJWT(guest, guestEmail, "Skill guest")
	if err != nil {
		t.Fatal(err)
	}

	runtime := f.Runtime(t, "Skill read runtime")
	agent := f.Agent(t, "Skill read agent", runtime)
	task := f.Task(t, agent, testutil.Cols{
		"runtime_id": runtime, "status": "running",
		"originator_user_id": member, "accountable_user_id": member,
	})

	const description = "Review the deployment checklist."
	const content = "Ask the release owner to check the test results."
	const fileContent = "Review the rollback steps."
	name := "skill-read-" + uuid.NewString()
	create := authRequest(t, http.MethodPost, "/api/skills", map[string]any{
		"name": name, "description": description, "content": content,
		"files": []map[string]string{{"path": "review.md", "content": fileContent}},
	})
	if create.StatusCode != http.StatusCreated {
		defer create.Body.Close()
		t.Fatalf("create skill: got %d, want 201", create.StatusCode)
	}
	var skill struct {
		ID string `json:"id"`
	}
	readJSON(t, create, &skill)
	if skill.ID == "" {
		t.Fatal("create skill response has no ID")
	}

	path := "/api/skills/" + skill.ID
	labelName := "Review checklist " + uuid.NewString()[:8]
	labelResponse := authRequest(t, http.MethodPost, "/api/labels", map[string]any{
		"name": labelName, "color": "#3b82f6", "resource_type": "skill",
	})
	if labelResponse.StatusCode != http.StatusCreated {
		labelResponse.Body.Close()
		t.Fatalf("create label: got %d, want 201", labelResponse.StatusCode)
	}
	var label struct {
		ID string `json:"id"`
	}
	readJSON(t, labelResponse, &label)
	attached := authRequest(t, http.MethodPost, path+"/labels", map[string]any{"label_id": label.ID})
	attached.Body.Close()
	if attached.StatusCode != http.StatusOK {
		t.Fatalf("attach label: got %d, want 200", attached.StatusCode)
	}
	reads := []struct{ path, contains string }{
		{"/api/skills", name},
		{path, content},
		{path + "/files", fileContent},
		{path + "/labels", labelName},
		{path + "/versions", name},
		{path + "/versions/1", content},
	}
	const memberSkillStatus = http.StatusOK
	for _, actor := range []struct {
		name, token string
		wantStatus  int
	}{
		{"owner session", testToken, http.StatusOK},
		{"member session", memberLogin, memberSkillStatus},
		{"member personal token", mintScopedPATDirect(t, member, []string{auth.PATScopeFull}, testWorkspaceID), memberSkillStatus},
		{"member-triggered task token", mintAgentTaskToken(t, agent, task, testUserID), memberSkillStatus},
		{"guest session", guestLogin, http.StatusForbidden},
	} {
		t.Run(actor.name, func(t *testing.T) {
			for _, read := range reads {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, testServer.URL+read.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+actor.token)
				req.Header.Set("X-Workspace-ID", testWorkspaceID)
				resp, err := testServer.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != actor.wantStatus {
					t.Errorf("GET %s: got %d, want %d", read.path, resp.StatusCode, actor.wantStatus)
					continue
				}
				if contains := strings.Contains(string(body), read.contains); contains != (actor.wantStatus == http.StatusOK) {
					t.Errorf("GET %s: fixture included = %v with HTTP %d", read.path, contains, resp.StatusCode)
				}
			}
		})
	}
}

func TestSkillReadRoutesUseCapabilityMiddleware(t *testing.T) {
	router, _ := NewRouterWithOptions(nil, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{})
	expected := map[string]bool{
		"/api/agents/{id}/skills":             false,
		"/api/skills":                         false,
		"/api/skills/{id}":                    false,
		"/api/skills/{id}/files":              false,
		"/api/skills/{id}/labels":             false,
		"/api/skills/{id}/versions":           false,
		"/api/skills/{id}/versions/{version}": false,
	}
	required := middlewareName(handler.RequireSkillRead)
	err := chi.Walk(router, func(method, path string, _ http.Handler, stack ...func(http.Handler) http.Handler) error {
		path = strings.TrimSuffix(path, "/")
		if _, tracked := expected[path]; !tracked || method != http.MethodGet {
			return nil
		}
		expected[path] = true
		for _, middleware := range stack {
			if middlewareName(middleware) == required {
				return nil
			}
		}
		t.Errorf("GET %s is missing RequireSkillRead", path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, found := range expected {
		if !found {
			t.Errorf("GET %s was not registered", path)
		}
	}
}
