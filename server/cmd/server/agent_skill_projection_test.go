package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestAgentResponsesProjectSkills(t *testing.T) {
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	email := "embedded-skill-" + uuid.NewString() + "@example.test"
	member := f.User(t, "Skill reader", email)
	f.Member(t, testWorkspaceID, member, "member")
	login, err := generateTestJWT(member, email, "Skill reader")
	if err != nil {
		t.Fatal(err)
	}

	runtime := f.Runtime(t, "Embedded skill runtime")
	agent := f.Agent(t, "Embedded skill agent", runtime, testutil.Cols{"owner_id": member})
	task := f.Task(t, agent, testutil.Cols{
		"runtime_id": runtime, "status": "running",
		"originator_user_id": member, "accountable_user_id": member,
	})
	name := "embedded-skill-" + uuid.NewString()
	create := authRequest(t, http.MethodPost, "/api/skills", map[string]any{
		"name": name, "description": "Fixture skill description.", "content": "Fixture skill body.",
	})
	if create.StatusCode != http.StatusCreated {
		defer create.Body.Close()
		t.Fatalf("create skill: got %d, want 201", create.StatusCode)
	}
	var skill struct{ ID string }
	readJSON(t, create, &skill)
	if skill.ID == "" {
		t.Fatal("create skill response has no ID")
	}
	f.Exec(t, "INSERT INTO agent_skill (agent_id, skill_id) VALUES ($1, $2)", agent, skill.ID)
	t.Cleanup(func() {
		if _, err := testPool.Exec(context.Background(), "DELETE FROM agent_skill WHERE agent_id = $1", agent); err != nil {
			t.Errorf("remove fixture skill binding: %v", err)
		}
	})

	call := func(t *testing.T, method, path, token, body string, wantStatus int, wantSkill bool) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, testServer.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Workspace-ID", testWorkspaceID)
		req.Header.Set("X-Client-Platform", "web")
		req.Header.Set("Content-Type", "application/json")
		resp, err := testServer.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != wantStatus {
			t.Errorf("%s %s: got %d, want %d", method, path, resp.StatusCode, wantStatus)
		}
		if got := strings.Contains(string(data), name) || strings.Contains(string(data), skill.ID); got != wantSkill {
			t.Errorf("%s %s: skill included = %v, want %v", method, path, got, wantSkill)
		}
		if (path == "/api/agents" || path == "/api/agents/"+agent) && !strings.Contains(string(data), agent) {
			t.Errorf("%s %s: agent disappeared from the response", method, path)
		}
	}

	const memberMayReadSkill = true
	path := "/api/agents/" + agent
	skillListStatus := http.StatusOK
	if !memberMayReadSkill {
		skillListStatus = http.StatusForbidden
	}

	for _, actor := range []struct{ name, token string }{
		{"session", login},
		{"personal token", mintScopedPATDirect(t, member, []string{auth.PATScopeFull}, testWorkspaceID)},
		{"task token", mintAgentTaskToken(t, agent, task, testUserID)},
	} {
		t.Run(actor.name, func(t *testing.T) {
			call(t, http.MethodGet, "/api/agents", actor.token, "", http.StatusOK, memberMayReadSkill)
			call(t, http.MethodGet, path, actor.token, "", http.StatusOK, memberMayReadSkill)
			call(t, http.MethodGet, path+"/skills", actor.token, "", skillListStatus, memberMayReadSkill)
		})
	}
	call(t, http.MethodPut, path+"/skills", login, `{"skill_ids":["`+skill.ID+`"]}`, http.StatusOK, memberMayReadSkill)
	call(t, http.MethodGet, path+"/skills", testToken, "", http.StatusOK, true)
}
