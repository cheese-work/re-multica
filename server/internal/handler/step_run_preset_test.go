package handler

import (
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// stepPresetPolicy offers three tiers on one runtime. The agent itself runs
// "gpt-frontier" at "max", which no tier uses.
func stepPresetPolicy(runtimeID string) string {
	return `{"revision": "p1", "runtime_id": "` + runtimeID + `", "servers": {}, "required": [], "base": [],
	  "tiers": {
	    "eco": {"revision": "eco-v1", "model": "gpt-small", "effort": "low", "servers": {}},
	    "balanced": {"revision": "balanced-v1", "model": "gpt-normal", "effort": "medium", "servers": {}},
	    "deep": {"revision": "deep-v1", "model": "gpt-large", "effort": "high", "servers": {}}
	  }}`
}

func claimStepRun(t *testing.T, fx squadBriefingClaimFixture, issueID, status string) *TaskAgentData {
	t.Helper()
	updateIssueForTest(t, issueID, map[string]any{"status": status}).Want(http.StatusOK)
	claim := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+fx.RuntimeID+"/tasks/claim", nil), "runtimeId", fx.RuntimeID)
	claim.Header.Set("X-Client-Capabilities", protocol.DaemonCapabilityWorkflowStatusRulesV1)
	var resp struct {
		Task *AgentTaskResponse `json:"task"`
	}
	testutil.Call(t, testHandler.ClaimTaskByRuntime, claim).Want(http.StatusOK).JSON(&resp)
	if resp.Task == nil || resp.Task.Agent == nil {
		t.Fatalf("%s: no claimed run", status)
	}
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed',completed_at=now() WHERE id=$1`, resp.Task.ID)
	return resp.Task.Agent
}

// A run a workflow step starts uses the tier the step names instead of the
// agent's own model (RC-331): an Eco step without cleared quality evidence
// runs Balanced, only a Deep step runs Deep, and without the workspace
// opt-in the agent's own model stays.
func TestWorkflowStepPresetPicksTheRunModel(t *testing.T) {
	seedTestCatalog(t)
	fx := newSquadBriefingClaimFixture(t, t.Context(), "Step preset")
	dbfx.Exec(t, `UPDATE agent SET model='gpt-frontier', thinking_level='max' WHERE id=$1`, fx.AgentID)
	cache := withModelListStores(t)
	if err := cache.Put(t.Context(), fx.RuntimeID, []ModelEntry{
		{ID: "gpt-frontier", Thinking: &ModelThinking{SupportedLevels: []ThinkingLevel{{Value: "max"}}}},
		{ID: "gpt-normal", Thinking: &ModelThinking{SupportedLevels: []ThinkingLevel{{Value: "medium"}}}},
		{ID: "gpt-large", Thinking: &ModelThinking{SupportedLevels: []ThinkingLevel{{Value: "high"}}}},
	}, nil, true); err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, `UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'::jsonb) || jsonb_build_object('run_presets', COALESCE(settings->'run_presets', '{}'::jsonb)),
		ARRAY['run_presets', $2::text], $3::jsonb) WHERE id=$1`, testWorkspaceID, fx.AgentID, stepPresetPolicy(fx.RuntimeID))
	t.Cleanup(func() {
		dbfx.Exec(t, `UPDATE workspace SET settings = (settings - 'run_preset_steps') #- ARRAY['run_presets', $2::text] WHERE id=$1`, testWorkspaceID, fx.AgentID)
	})

	wf := createTestWorkflow(t, "Step preset flow "+workflowTestSuffix(), "in_progress", "in_review")
	projectID := createWorkflowTestProject(t, "Step preset project")
	setProjectWorkflow(t, projectID, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)
	dbfx.Exec(t, `UPDATE issue SET project_id=$2,status='todo' WHERE id=$1`, fx.IssueID, projectID)
	for status, preset := range map[string]string{"in_progress": "eco", "in_review": "deep"} {
		setWorkflowHandoff(t, wf.ID, status, map[string]any{
			"handler": map[string]any{"type": "agent", "id": fx.AgentID}, "instructions": "Work the " + status + " step.",
			"next_status_key": "done", "back_status_key": "todo", "preset": preset,
		}).Want(http.StatusOK)
	}

	if got := claimStepRun(t, fx, fx.IssueID, "in_progress"); got.Model != "gpt-frontier" || got.ThinkingLevel != "max" {
		t.Fatalf("without the opt-in: %s/%s, want the agent's frontier/max", got.Model, got.ThinkingLevel)
	}
	dbfx.Exec(t, `UPDATE workspace SET settings = settings || '{"run_preset_steps": true}'::jsonb WHERE id=$1`, testWorkspaceID)
	if got := claimStepRun(t, fx, fx.IssueID, "in_review"); got.Model != "gpt-large" || got.ThinkingLevel != "high" {
		t.Fatalf("deep step: %s/%s, want large/high", got.Model, got.ThinkingLevel)
	}
	if got := claimStepRun(t, fx, fx.IssueID, "in_progress"); got.Model != "gpt-normal" || got.ThinkingLevel != "medium" {
		t.Fatalf("eco step without quality evidence: %s/%s, want Balanced normal/medium", got.Model, got.ThinkingLevel)
	}
}

// A step preset is kept when a client that predates the field resends the
// step without it, and cleared by an explicit empty value.
func TestWorkflowStepPresetSurvivesOlderClients(t *testing.T) {
	prev := []issueworkflow.Step{{StatusKey: "in_progress", Preset: "eco"}}
	if got := payloadToStep("in_progress", IssueWorkflowStepPayload{}, prev); got.Preset != "eco" {
		t.Fatalf("omitted preset = %q, want the stored eco", got.Preset)
	}
	empty := ""
	if got := payloadToStep("in_progress", IssueWorkflowStepPayload{Preset: &empty}, prev); got.Preset != "" {
		t.Fatalf("explicit empty preset = %q, want it cleared", got.Preset)
	}
}

// A tier may only keep the agent in its own model lab, so cross-lab review
// stays independent: an OpenAI-lab reviewer never reviews work an
// Anthropic-lab author ran on an OpenAI model (RC-331). Unknown labs refuse.
func TestStepPresetStaysInTheAgentsLab(t *testing.T) {
	for _, tc := range []struct {
		agentModel, provider, tierModel string
		want                            bool
	}{
		{"gpt-6.3-astra", "codex", "gpt-6-luna", true},
		{"", "codex", "gpt-6.1-sol", true},
		{"claude-opus-5-5", "claude", "gpt-6-luna", false},
		{"gpt-6.3-astra", "codex", "claude-opus-5-5", false},
		{"gpt-6.3-astra", "codex", "helium", false},
		{"", "hermes", "gpt-6-luna", false},
	} {
		if got := sameLabTier(tc.agentModel, tc.provider, tc.tierModel); got != tc.want {
			t.Errorf("sameLabTier(%q, %q, %q) = %v, want %v", tc.agentModel, tc.provider, tc.tierModel, got, tc.want)
		}
	}
}
