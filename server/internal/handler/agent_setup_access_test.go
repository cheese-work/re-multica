package handler

import (
	"encoding/json"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"net/http"
	"strings"
	"testing"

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
	if strings.Contains(string(raw), "EventCanary751") || strings.Contains(string(raw), `"instructions"`) {
		t.Fatal("event contains setup")
	}
	if !strings.Contains(string(raw), `"setup_redacted":true`) {
		t.Fatal("event missing partial signal")
	}
}
