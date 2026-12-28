package handler

import (
	"encoding/json"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestAgentSetupMarkerVisibility(t *testing.T) {
	f := newGuestFixture(t)
	member := createPlainMember(t, f.marker+"-reader@multica.test")
	admin := createPlainMember(t, f.marker+"-admin@multica.test")
	dbfx.Exec(t, `UPDATE member SET role = 'admin' WHERE workspace_id=$1 AND user_id=$2`, testWorkspaceID, admin)
	const marker = "SetupVisibilityCanary751"
	private := dbfx.Agent(t, "Private canary", testRuntimeID, testutil.Cols{"instructions": marker, "permission_mode": "private"})
	shared := dbfx.Agent(t, "Shared canary", testRuntimeID, testutil.Cols{"instructions": marker, "permission_mode": "public_to"})
	dbfx.Insert(t, "agent_invocation_target", testutil.Cols{"agent_id": shared, "target_type": "workspace", "target_id": testWorkspaceID})
	task := dbfx.Task(t, shared, testutil.Cols{"originator_user_id": member, "accountable_user_id": member, "status": "running", "runtime_id": testRuntimeID})
	dbfx.Comment(t, f.sharedIssue, "Seen canaries", testutil.Cols{"author_type": "agent", "author_id": private})
	guest := guestRequest(t, testHandler.ListAgents, f.guest, "GET", "/api/agents", nil).Want(http.StatusOK)
	if strings.Contains(guest.Body.String(), marker) {
		t.Fatal("guest agent list contains setup")
	}
	automation := dbfx.Task(t, shared, testutil.Cols{"runtime_id": testRuntimeID})
	for _, tc := range []struct {
		name, user, agent, task string
		want                    bool
	}{
		{"automation", testUserID, private, automation, true},
		{"owner", testUserID, private, "", true}, {"admin", admin, private, "", true},
		{"member private", member, private, "", false}, {"member shared", member, shared, "", true},
		{"agent member private", testUserID, private, task, false}, {"agent member shared", testUserID, shared, task, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := asUser(newRequest(http.MethodGet, "/api/agents/"+tc.agent, nil), tc.user)
			req = withURLParams(req, "id", tc.agent)
			if tc.task != "" {
				req.Header.Set("X-Workspace-ID", testWorkspaceID)
				req.Header.Set("X-Actor-Source", "task_token")
				req.Header.Set("X-Agent-ID", shared)
				req.Header.Set("X-Task-ID", tc.task)
			}
			rec := testutil.Call(t, inboxWorkspaceHandler(testHandler.GetAgent), req)
			if tc.name == "member private" {
				if rec.Code != http.StatusForbidden {
					t.Fatalf("member GET = %d", rec.Code)
				}
				return
			}
			if rec.Code != 200 {
				t.Fatalf("GET = %d %s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), marker) != tc.want {
				t.Fatalf("marker visibility = %s", rec.Body.String())
			}
			if !tc.want && !strings.Contains(rec.Body.String(), `"setup_redacted":true`) {
				t.Fatal("missing redaction signal")
			}
		})
	}
	a, err := testHandler.Queries.GetAgent(t.Context(), parseUUID(private))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(broadcastAgentResponse(testHandler.agentToResponse(a)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), marker) {
		t.Fatal("broadcast contains setup marker")
	}
}

func TestGuestWorkflowSetupMarker(t *testing.T) {
	f := newGuestFixture(t)
	const marker = "WorkflowVisibilityCanary751"
	steps := statusSteps("in_progress", "blocked")
	steps[0]["instructions"] = marker
	steps[0]["handler"] = map[string]any{"type": "agent", "id": dbfx.Agent(t, "Workflow canary", testRuntimeID)}
	createTestWorkflowSteps(t, f.marker, steps)
	member := createPlainMember(t, f.marker+"-workflow@multica.test")
	for _, tc := range []struct {
		user string
		want bool
	}{{testUserID, true}, {member, true}, {f.guest, false}} {
		rec := guestRequest(t, testHandler.ListIssueWorkflows, tc.user, "GET", "/api/issue-workflows", nil)
		rec.Want(http.StatusOK)
		if strings.Contains(rec.Body.String(), marker) != tc.want {
			t.Fatalf("workflow marker visible to %s: %s", tc.user, rec.Body.String())
		}
	}
}

func TestRedactedAgentCannotOverwriteSetup(t *testing.T) {
	id := dbfx.Agent(t, "Editor canary", testRuntimeID, testutil.Cols{"instructions": "EditorCanary751"})
	req := withURLParams(newRequest("PATCH", "/api/agents/"+id, map[string]any{"setup_redacted": true, "instructions": ""}), "id", id)
	testutil.Call(t, testHandler.UpdateAgent, req).Want(http.StatusBadRequest)
	a, err := testHandler.Queries.GetAgent(t.Context(), parseUUID(id))
	if err != nil {
		t.Fatal(err)
	}
	if a.Instructions != "EditorCanary751" {
		t.Fatal("redacted reply overwrote instructions")
	}
}

func TestAgentEditEventOmitsSetup(t *testing.T) {
	id := dbfx.Agent(t, "Event canary", testRuntimeID, testutil.Cols{"instructions": "EventCanary751"})
	h := *testHandler
	h.Bus = events.New()
	var got []events.Event
	h.Bus.Subscribe(protocol.EventAgentStatus, func(e events.Event) { got = append(got, e) })
	req := withURLParams(newRequest("PATCH", "/api/agents/"+id, map[string]any{"name": "Edited event canary"}), "id", id)
	testutil.Call(t, h.UpdateAgent, req).Want(http.StatusOK)
	if len(got) != 1 {
		t.Fatalf("events = %d", len(got))
	}
	raw, err := json.Marshal(got[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "EventCanary751") || strings.Contains(string(raw), `"instructions"`) || strings.Contains(string(raw), `"runtime_config"`) {
		t.Fatal("event contains setup")
	}
	if !strings.Contains(string(raw), `"setup_redacted":true`) {
		t.Fatal("event missing partial signal")
	}
}

func TestGuestAgentReplyPreservesCardFields(t *testing.T) {
	f := newGuestFixture(t)
	a := dbfx.Agent(t, "Archived projection", "", testutil.Cols{"archived_at": time.Now()})
	dbfx.Comment(t, f.sharedIssue, "x", testutil.Cols{"author_type": "agent", "author_id": a})
	rec := guestRequest(t, testHandler.ListAgents, f.guest, "GET", "/api/agents?include_archived=true", nil).Want(200)
	t.Log(rec.Body.String())
	if !strings.Contains(rec.Body.String(), `"skills":[]`) || !strings.Contains(rec.Body.String(), `"archived_at":"`) {
		t.Fatal("guest row lost skills/archived_at")
	}
}

func agentMutationRequest(t *testing.T, m, path, id, agent, task string, body any) *http.Request {
	req := asUser(newRequest(m, path, body), testUserID)
	if id != "" {
		req = withURLParams(req, "id", id)
	}
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("X-Actor-Source", "task_token")
	req.Header.Set("X-Agent-ID", agent)
	req.Header.Set("X-Task-ID", task)
	return req
}

func TestAgentMutationReplyProjection(t *testing.T) {
	f := newGuestFixture(t)
	member := createPlainMember(t, f.marker+"-projection@multica.test")
	const marker = "MutationProjectionCanary"
	private := dbfx.Agent(t, "Private projection", testRuntimeID, testutil.Cols{"instructions": marker, "permission_mode": "private"})
	shared := dbfx.Agent(t, "Shared projection", testRuntimeID, testutil.Cols{"permission_mode": "public_to"})
	dbfx.Insert(t, "agent_invocation_target", testutil.Cols{"agent_id": shared, "target_type": "workspace", "target_id": testWorkspaceID})
	task := dbfx.Task(t, shared, testutil.Cols{"originator_user_id": member, "accountable_user_id": member, "status": "running", "runtime_id": testRuntimeID})
	t.Run("list", func(t *testing.T) {
		rec := testutil.Call(t, inboxWorkspaceHandler(testHandler.ListAgents), agentMutationRequest(t, "GET", "/api/agents", "", shared, task, nil))
		if rec.Code != 200 || strings.Contains(rec.Body.String(), marker) || !strings.Contains(rec.Body.String(), private) {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
	})
	t.Run("put", func(t *testing.T) {
		rec := testutil.Call(t, inboxWorkspaceHandler(testHandler.UpdateAgent), agentMutationRequest(t, "PUT", "/api/agents/"+private, private, shared, task, map[string]any{}))
		rec.Want(http.StatusOK)
		if !strings.Contains(rec.Body.String(), `"setup_redacted":true`) {
			t.Fatal("missing partial signal")
		}
		if strings.Contains(rec.Body.String(), marker) {
			t.Fatalf("PUT %d returned marker", rec.Code)
		}
		t.Log(rec.Code, rec.Body.String())
	})
	for _, mutation := range []struct {
		name, method, path string
		handler            http.HandlerFunc
	}{
		{"archive", "POST", "/api/agents/" + private + "/archive", testHandler.ArchiveAgent},
		{"restore", "POST", "/api/agents/" + private + "/restore", testHandler.RestoreAgent},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			rec := testutil.Call(t, inboxWorkspaceHandler(mutation.handler), agentMutationRequest(t, mutation.method, mutation.path, private, shared, task, map[string]any{}))
			rec.Want(http.StatusOK)
			if strings.Contains(rec.Body.String(), marker) || !strings.Contains(rec.Body.String(), `"setup_redacted":true`) {
				t.Fatalf("unexpected response: %s", rec.Body.String())
			}
		})
	}
	owner := testutil.Call(t, testHandler.UpdateAgent, withURLParams(newRequest("PUT", "/api/agents/"+private, map[string]any{}), "id", private)).Want(http.StatusOK)
	if !strings.Contains(owner.Body.String(), marker) {
		t.Fatal("owner response missing setup")
	}
}

// Decode the wire payload so broadcast assertions do not depend on its Go type.
func decodeAgentEventResponse(t *testing.T, payload any) AgentResponse {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var agent AgentResponse
	if err := json.Unmarshal(raw, &agent); err != nil {
		t.Fatal(err)
	}
	return agent
}

func TestMikaReplyMarkerVisibility(t *testing.T) {
	cleanupMika(t)
	f := newGuestFixture(t)
	runtimeID := handlerTestRuntimeID(t)
	body := map[string]any{"runtime_id": runtimeID, "language": "en"}
	created := createMika(t, body)
	if created.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", created.Code, created.Body.String())
	}
	mikaID := decodeAgent(t, created).ID
	const marker = "MikaReplyCanary751"
	member := createPlainMember(t, f.marker+"-mika@multica.test")
	caller := dbfx.Agent(t, "Reply reader", runtimeID)
	for _, tc := range []struct {
		name, originator, mode string
		wantSetup              bool
	}{
		{"restricted", member, "private", false},
		{"limited", f.guest, "public_to", false},
		{"shared", member, "public_to", true},
		{"owner", testUserID, "private", true},
		{"automation", "", "private", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbfx.Exec(t, `UPDATE agent SET instructions=$2, permission_mode=$3 WHERE id=$1`, mikaID, marker, tc.mode)
			cols := testutil.Cols{"status": "running", "runtime_id": runtimeID}
			if tc.originator != "" {
				cols["originator_user_id"] = tc.originator
				cols["accountable_user_id"] = tc.originator
			}
			task := dbfx.Task(t, caller, cols)
			req := agentMutationRequest(t, "POST", "/api/agents/mika", "", caller, task, body)
			rec := testutil.Call(t, inboxWorkspaceHandler(testHandler.CreateMikaAgent), req).Want(http.StatusOK)
			var reply mikaAgentResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			if reply.ID != mikaID || reply.OnboardingSession == nil || reply.OnboardingSession.ID == "" {
				t.Fatalf("missing identity or onboarding conversation: %s", rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), marker) != tc.wantSetup || reply.SetupRedacted == tc.wantSetup {
				t.Fatalf("unexpected setup projection for %s", tc.name)
			}
			if !tc.wantSetup && reply.SystemInstructions != "" {
				t.Fatal("partial reply includes system instructions")
			}
		})
	}
}
