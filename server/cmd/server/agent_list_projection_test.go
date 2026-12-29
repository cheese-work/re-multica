package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestAgentListProjectsSetupForTaskOriginator(t *testing.T) {
	fixture := testutil.New(testPool, testWorkspaceID, testUserID)
	originator := fixture.User(t, "List reader", "agent-list-"+uuid.NewString()+"@example.test")
	fixture.Member(t, testWorkspaceID, originator, "member")
	runtime := fixture.Runtime(t, "List projection runtime")

	const privateInstructions = "Review the private checklist."
	const sharedInstructions = "Review the shared checklist."
	privateAgent := fixture.Agent(t, "Private list agent", runtime, testutil.Cols{
		"instructions": privateInstructions,
	})
	sharedAgent := fixture.Agent(t, "Shared list agent", runtime, testutil.Cols{
		"instructions":    sharedInstructions,
		"permission_mode": "public_to",
	})
	fixture.Insert(t, "agent_invocation_target", testutil.Cols{
		"agent_id": sharedAgent, "target_type": "workspace", "target_id": testWorkspaceID,
	})
	task := fixture.Task(t, sharedAgent, testutil.Cols{
		"runtime_id": runtime, "status": "running",
		"originator_user_id": originator, "accountable_user_id": originator,
	})

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, testServer.URL+"/api/agents", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+mintAgentTaskToken(t, sharedAgent, task, testUserID))
	// This client receives full rows when access permits setup text.
	req.Header.Set("X-Client-Platform", "web")
	resp, err := testServer.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list agents: got HTTP %d, want 200", resp.StatusCode)
	}

	var rows []struct {
		ID            string `json:"id"`
		Instructions  string `json:"instructions"`
		SetupRedacted bool   `json:"setup_redacted"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rows); err != nil {
		t.Fatal(err)
	}
	var privateFound, sharedFound bool
	for _, row := range rows {
		switch row.ID {
		case privateAgent:
			privateFound = true
			if !row.SetupRedacted || row.Instructions != "" {
				t.Error("private row must mark setup as redacted and omit the instructions")
			}
		case sharedAgent:
			sharedFound = true
			if row.SetupRedacted || row.Instructions != sharedInstructions {
				t.Error("shared row must include the stored instructions")
			}
		}
	}
	if !privateFound || !sharedFound {
		t.Fatalf("expected both list rows, got private=%v shared=%v", privateFound, sharedFound)
	}
}
