package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestAgentSkillProjectionWithoutSkillRead(t *testing.T) {
	user := skillAccessMember(t, "projection")
	runtime := createRuntimeLocalSkillTestRuntime(t, user)
	agent := dbfx.Agent(t, "Skill projection agent", runtime, testutil.Cols{"owner_id": user})
	task := dbfx.Task(t, agent, testutil.Cols{
		"runtime_id": runtime, "status": "running", "originator_user_id": user, "accountable_user_id": user,
	})
	var skill SkillWithFilesResponse
	createSkillAs(t, user, map[string]any{"content": "Skill projection fixture"}).Want(http.StatusCreated).JSON(&skill)
	dbfx.InsertNoID(t, "agent_skill", testutil.Cols{"agent_id": agent, "skill_id": skill.ID}, "agent_id = $1", agent)

	h := *testHandler
	h.Bus = events.New()
	var published []events.Event
	for _, event := range []string{protocol.EventAgentStatus, protocol.EventAgentArchived, protocol.EventAgentRestored} {
		h.Bus.Subscribe(event, func(e events.Event) { published = append(published, e) })
	}

	path := "/api/agents/" + agent
	memberRequest := func(method, path string, body any, allowed bool) *http.Request {
		req := withURLParam(newRequestAs(user, method, path, body), "id", agent)
		req = withMemberEvalCtx(t, req, user)
		if allowed {
			return req
		}
		// Model the downstream membership of a caller without skill.read.
		// Keep the persisted member and agent owner for the existing write gates.
		member, _ := ctxMember(req.Context())
		member.Role = "test-no-skill-read"
		return req.WithContext(middleware.SetMemberContext(req.Context(), testWorkspaceID, member))
	}
	checkBody := func(t *testing.T, resp *testutil.Response, wantSkill bool) {
		t.Helper()
		body := resp.Text()
		if included := strings.Contains(body, skill.ID) || strings.Contains(body, skill.Name); included != wantSkill {
			t.Fatalf("skill summary present = %v, want %v", included, wantSkill)
		}
	}

	binding := map[string]any{"skill_ids": []string{skill.ID}}
	for _, endpoint := range []struct {
		name, method, path string
		handler            http.HandlerFunc
		body               any
		agentResponse      bool
	}{
		{"list", http.MethodGet, "/api/agents", h.ListAgents, nil, true},
		{"detail", http.MethodGet, path, h.GetAgent, nil, true},
		{"replace bindings", http.MethodPut, path + "/skills", h.SetAgentSkills, binding, false},
	} {
		t.Run(endpoint.name, func(t *testing.T) {
			for _, allowed := range []bool{true, false} {
				req := memberRequest(endpoint.method, endpoint.path, endpoint.body, allowed)
				if endpoint.name == "list" {
					// The list resolves setup access through the task originator.
					// Exercise the skill gate separately from setup redaction.
					req.Header.Set("X-Actor-Source", "task_token")
					req.Header.Set("X-Agent-ID", agent)
					req.Header.Set("X-Task-ID", task)
				}
				resp := testutil.Call(t, endpoint.handler, req).Want(http.StatusOK)
				checkBody(t, resp, allowed)
				if endpoint.agentResponse && !strings.Contains(resp.Text(), agent) {
					t.Fatal("skill projection removed the agent")
				}
			}
		})
	}

	for _, mutation := range []struct {
		name, method, path string
		handler            http.HandlerFunc
		body               any
		status             int
		event              string
	}{
		{"update", http.MethodPut, path, h.UpdateAgent, map[string]any{"name": "Renamed projection agent"}, http.StatusOK, protocol.EventAgentStatus},
		{"archive", http.MethodPost, path + "/archive", h.ArchiveAgent, nil, http.StatusOK, protocol.EventAgentArchived},
		{"restore", http.MethodPost, path + "/restore", h.RestoreAgent, nil, http.StatusOK, protocol.EventAgentRestored},
		{"env", http.MethodPut, path + "/env", h.UpdateAgentEnv, map[string]any{"custom_env": map[string]string{"EXAMPLE": "one"}}, http.StatusOK, protocol.EventAgentStatus},
		{"env batch", http.MethodPost, "/api/agents/env/batch", h.BatchUpdateAgentEnv, map[string]any{"agent_ids": []string{agent}, "set": map[string]string{"EXAMPLE": "two"}}, http.StatusOK, protocol.EventAgentStatus},
		{"runtime skill", http.MethodPut, path + "/runtime-skills/enabled", h.SetAgentRuntimeSkillEnabled, map[string]any{"runtime_id": runtime, "root": "provider", "key": "fixture", "enabled": false}, http.StatusNoContent, protocol.EventAgentStatus},
		{"binding event", http.MethodPut, path + "/skills", h.SetAgentSkills, binding, http.StatusOK, protocol.EventAgentStatus},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			published = nil
			req := memberRequest(mutation.method, mutation.path, mutation.body, false)
			checkBody(t, testutil.Call(t, mutation.handler, req).Want(mutation.status), false)
			if len(published) != 1 || published[0].Type != mutation.event {
				t.Fatalf("broadcasts = %v, want one %s", published, mutation.event)
			}
			payload := published[0].Payload.(map[string]any)
			broadcastID := payload["agent_id"]
			if nested, ok := payload["agent"].(map[string]any); ok {
				broadcastID = nested["id"]
				if _, present := nested["skills"]; present {
					t.Error("agent broadcast includes skills")
				}
			}
			if broadcastID != agent {
				t.Errorf("broadcast identifies agent %v, want %s", broadcastID, agent)
			}
			if _, present := payload["skills"]; present {
				t.Error("binding broadcast includes skills")
			}
		})
	}
}
