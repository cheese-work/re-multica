package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// stepPresetPolicy offers three tiers on one runtime. The agent itself runs
// "gpt-frontier" at "max", which no tier uses.
func stepPresetPolicy(runtimeID, eco, balanced, deep string) string {
	return `{"revision": "p1", "runtime_id": "` + runtimeID + `", "servers": {}, "required": [], "base": [],
	  "tiers": {
	    "eco": {"revision": "eco-v1", "model": "` + eco + `", "effort": "low", "servers": {}},
	    "balanced": {"revision": "balanced-v1", "model": "` + balanced + `", "effort": "medium", "servers": {}},
	    "deep": {"revision": "deep-v1", "model": "` + deep + `", "effort": "high", "servers": {}}
	  }}`
}

// newStepPresetFixture hands in_progress and in_review of a new workflow to a
// "gpt-frontier" agent with the given step presets, and stores the agent's
// policy over the tier models. The runtime's catalog lists models.
func newStepPresetFixture(t *testing.T, name string, presets map[string]string, eco, balanced, deep string, models ...string) squadBriefingClaimFixture {
	t.Helper()
	seedTestCatalog(t)
	fx := newSquadBriefingClaimFixture(t, t.Context(), name)
	dbfx.Exec(t, `UPDATE agent SET model='gpt-frontier', thinking_level='max' WHERE id=$1`, fx.AgentID)
	entries := []ModelEntry{{ID: "gpt-frontier", Thinking: &ModelThinking{SupportedLevels: []ThinkingLevel{{Value: "max"}}}}}
	for _, m := range models {
		entries = append(entries, ModelEntry{ID: m, Thinking: &ModelThinking{SupportedLevels: []ThinkingLevel{{Value: "low"}, {Value: "medium"}, {Value: "high"}}}})
	}
	if err := withModelListStores(t).Put(t.Context(), fx.RuntimeID, entries, nil, true); err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, `UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'::jsonb) || jsonb_build_object('run_presets', COALESCE(settings->'run_presets', '{}'::jsonb)),
		ARRAY['run_presets', $2::text], $3::jsonb) WHERE id=$1`, testWorkspaceID, fx.AgentID, stepPresetPolicy(fx.RuntimeID, eco, balanced, deep))
	t.Cleanup(func() {
		dbfx.Exec(t, `UPDATE workspace SET settings = settings #- ARRAY['run_presets', $2::text] WHERE id=$1`, testWorkspaceID, fx.AgentID)
	})
	wf := createTestWorkflow(t, name+" flow "+workflowTestSuffix(), "in_progress", "in_review")
	projectID := createWorkflowTestProject(t, name+" project")
	setProjectWorkflow(t, projectID, map[string]any{"workflow_id": wf.ID}).Want(http.StatusOK)
	dbfx.Exec(t, `UPDATE issue SET project_id=$2,status='todo' WHERE id=$1`, fx.IssueID, projectID)
	for status, preset := range presets {
		setWorkflowHandoff(t, wf.ID, status, map[string]any{
			"handler": map[string]any{"type": "agent", "id": fx.AgentID}, "instructions": "Work the " + status + " step.",
			"next_status_key": "done", "back_status_key": "todo", "preset": preset,
		}).Want(http.StatusOK)
	}
	return fx
}

func enableStepPresets(t *testing.T) {
	t.Helper()
	dbfx.Exec(t, `UPDATE workspace SET settings = COALESCE(settings, '{}'::jsonb) || '{"run_preset_steps": true}'::jsonb WHERE id=$1`, testWorkspaceID)
	t.Cleanup(func() {
		dbfx.Exec(t, `UPDATE workspace SET settings = settings - 'run_preset_steps' WHERE id=$1`, testWorkspaceID)
	})
}

// claimStep moves the issue into status and claims the step's run. A run the
// claim settles before launch returns nil.
func claimStep(t *testing.T, fx squadBriefingClaimFixture, status string) *AgentTaskResponse {
	t.Helper()
	updateIssueForTest(t, fx.IssueID, map[string]any{"status": status}).Want(http.StatusOK)
	claim := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+fx.RuntimeID+"/tasks/claim", nil), "runtimeId", fx.RuntimeID)
	claim.Header.Set("X-Client-Capabilities", protocol.DaemonCapabilityWorkflowStatusRulesV1+","+protocol.DaemonCapabilityCodexDifficultyRoutingV1)
	var resp struct {
		Task *AgentTaskResponse `json:"task"`
	}
	testutil.Call(t, testHandler.ClaimTaskByRuntime, claim).Want(http.StatusOK).JSON(&resp)
	if resp.Task != nil {
		dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed',completed_at=now() WHERE id=$1`, resp.Task.ID)
	}
	return resp.Task
}

func claimStepRun(t *testing.T, fx squadBriefingClaimFixture, status string) *TaskAgentData {
	t.Helper()
	task := claimStep(t, fx, status)
	if task == nil || task.Agent == nil {
		t.Fatalf("%s: no claimed run", status)
	}
	return task.Agent
}

// A run a workflow step starts uses the tier the step names instead of the
// agent's own model (RC-331): an Eco step without cleared quality evidence
// runs Balanced, only a Deep step runs Deep, and without the workspace
// opt-in the agent's own model stays.
func TestWorkflowStepPresetPicksTheRunModel(t *testing.T) {
	fx := newStepPresetFixture(t, "Step preset", map[string]string{"in_progress": "eco", "in_review": "deep"},
		"gpt-small", "gpt-normal", "gpt-large", "gpt-normal", "gpt-large")
	if got := claimStepRun(t, fx, "in_progress"); got.Model != "gpt-frontier" || got.ThinkingLevel != "max" {
		t.Fatalf("without the opt-in: %s/%s, want the agent's frontier/max", got.Model, got.ThinkingLevel)
	}
	enableStepPresets(t)
	if got := claimStepRun(t, fx, "in_review"); got.Model != "gpt-large" || got.ThinkingLevel != "high" {
		t.Fatalf("deep step: %s/%s, want large/high", got.Model, got.ThinkingLevel)
	}
	if got := claimStepRun(t, fx, "in_progress"); got.Model != "gpt-normal" || got.ThinkingLevel != "medium" {
		t.Fatalf("eco step without quality evidence: %s/%s, want Balanced normal/medium", got.Model, got.ThinkingLevel)
	}
}

func TestWorkflowStepPresetDiscoversMissingCatalog(t *testing.T) {
	fx := newStepPresetFixture(t, "Cold step preset", map[string]string{"in_progress": "balanced"},
		"gpt-small", "gpt-normal", "gpt-large", "gpt-normal")
	enableStepPresets(t)
	if err := testHandler.ModelCatalogCache.Invalidate(t.Context(), fx.RuntimeID); err != nil {
		t.Fatal(err)
	}
	updateIssueForTest(t, fx.IssueID, map[string]any{"status": "in_progress"}).Want(http.StatusOK)

	claim := func() []AgentTaskResponse {
		t.Helper()
		req := batchClaimRequest(testWorkspaceID, []string{fx.RuntimeID}, 1, "")
		req.Header.Set("X-Client-Capabilities", protocol.DaemonCapabilityWorkflowStatusRulesV1)
		var resp struct {
			Tasks []AgentTaskResponse `json:"tasks"`
		}
		testutil.Call(t, testHandler.ClaimTasksByRuntime, req).Want(http.StatusOK).JSON(&resp)
		return resp.Tasks
	}
	first := claim()
	var taskID, state string
	if err := testPool.QueryRow(t.Context(), `SELECT id, status FROM agent_task_queue
		WHERE issue_id=$1 AND workflow_step='in_progress'`, fx.IssueID).Scan(&taskID, &state); err != nil {
		t.Fatal(err)
	}
	if state != "dispatched" || len(first) != 0 {
		t.Fatalf("cold catalog: task %s, batch returned %d tasks, want dispatched awaiting discovery", state, len(first))
	}

	ack, _, err := testHandler.processHeartbeat(t.Context(), fx.RuntimeID, protocol.DaemonHeartbeatRequestPayload{}, nil)
	if err != nil || ack.PendingModelList == nil {
		t.Fatalf("heartbeat did not receive a model discovery request: %v", err)
	}
	report := withURLParams(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+fx.RuntimeID+"/models/"+ack.PendingModelList.ID+"/result", map[string]any{
		"status": "completed",
		"models": []ModelEntry{{ID: "gpt-normal", Thinking: &ModelThinking{SupportedLevels: []ThinkingLevel{{Value: "medium"}}}}},
	}), "runtimeId", fx.RuntimeID, "requestId", ack.PendingModelList.ID)
	testutil.Call(t, testHandler.ReportModelListResult, report).Want(http.StatusOK)

	// Age the dispatch and expire its prepare lease as a later poll would see them.
	dbfx.Exec(t, `UPDATE agent_task_queue SET dispatched_at=now()-interval '2 minutes',
		prepare_lease_expires_at=NULL WHERE id=$1`, taskID)
	retry := claim()
	if len(retry) != 1 || retry[0].Agent == nil || retry[0].ID != taskID ||
		retry[0].Agent.Model != "gpt-normal" || retry[0].Agent.ThinkingLevel != "medium" {
		t.Fatalf("want the original task on gpt-normal/medium after discovery, got %+v", retry)
	}
}

// An opted-in step whose tier cannot run is refused before launch, never run
// on the agent's own frontier model: a tier model the runtime does not list,
// and a listed model from another lab on a mixed-lab catalog (RC-331).
func TestWorkflowStepPresetRefusesADeniedTier(t *testing.T) {
	fx := newStepPresetFixture(t, "Denied step preset", map[string]string{"in_progress": "balanced", "in_review": "deep"},
		"gpt-small", "gpt-unlisted", "claude-large", "claude-large")
	enableStepPresets(t)
	for _, status := range []string{"in_progress", "in_review"} {
		if task := claimStep(t, fx, status); task != nil {
			t.Fatalf("%s: claimed %s/%s, want the run refused before launch", status, task.Agent.Model, task.Agent.ThinkingLevel)
		}
		var state, reason string
		if err := testPool.QueryRow(t.Context(), `SELECT status, COALESCE(failure_reason, '') FROM agent_task_queue
			WHERE issue_id=$1 AND workflow_step=$2 ORDER BY created_at DESC LIMIT 1`, fx.IssueID, status).Scan(&state, &reason); err != nil {
			t.Fatal(err)
		}
		if state != "failed" || reason != "agent_error.missing_config" {
			t.Fatalf("%s: task %s/%q, want failed/agent_error.missing_config", status, state, reason)
		}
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

// Claim-time metadata survives workflow edits and labels the effective tier.
func TestWorkflowStepPresetLabelsHistory(t *testing.T) {
	fx := newStepPresetFixture(t, "Step label", map[string]string{"in_progress": "eco", "in_review": "deep"},
		"gpt-small", "gpt-normal", "gpt-large", "gpt-normal", "gpt-large")
	plain := claimStep(t, fx, "in_progress")
	enableStepPresets(t)
	deep := claimStep(t, fx, "in_review")
	balanced := claimStep(t, fx, "in_progress")
	if plain == nil || deep == nil || balanced == nil {
		t.Fatal("missing claimed task")
	}
	t.Cleanup(func() {
		for _, id := range []string{plain.ID, deep.ID, balanced.ID} {
			dbfx.Exec(t, "DELETE FROM agent_task_run_preset_attempt WHERE task_id=$1", id)
		}
	})
	// Removing the current workflow cannot change what an earlier run used.
	dbfx.Exec(t, "UPDATE issue SET project_id=NULL WHERE id=$1", fx.IssueID)
	for _, view := range []string{"", "?view=timeline"} {
		req := withURLParam(newRequest(http.MethodGet, "/api/issues/"+fx.IssueID+"/task-runs"+view, nil), "id", fx.IssueID)
		w := httptest.NewRecorder()
		testHandler.ListTasksByIssue(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("history: %d %s", w.Code, w.Body.String())
		}
		var rows []AgentTaskResponse
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		byID := map[string]*TaskPresetData{}
		for _, row := range rows {
			byID[row.ID] = row.Preset
		}
		if byID[plain.ID] != nil {
			t.Errorf("plain run carries preset: %+v", byID[plain.ID])
		}
		for id, want := range map[string]TaskPresetData{deep.ID: {Tier: "deep", Effort: "high"}, balanced.ID: {Tier: "balanced", Effort: "medium"}} {
			if got := byID[id]; got == nil || *got != want {
				t.Errorf("run %s preset = %+v, want %+v", id, got, want)
			}
		}
	}
	dbfx.Exec(t, "UPDATE agent_task_queue SET dispatched_at=dispatched_at+interval '1 second' WHERE id=$1", balanced.ID)
	var id pgtype.UUID
	if err := id.Scan(balanced.ID); err != nil {
		t.Fatal(err)
	}
	labels, err := testHandler.Queries.ListWorkflowStepPresetLabels(t.Context(), []pgtype.UUID{id})
	if err != nil {
		t.Fatal(err)
	}
	if len(labels) != 0 {
		t.Fatalf("older claim label leaked into retry: %+v", labels)
	}
}

// A token write failure rolls back the label along with claim delivery.
func TestWorkflowStepPresetLabelRollsBackOnDeliveryFailure(t *testing.T) {
	fx := newStepPresetFixture(t, "Step rollback", map[string]string{"in_progress": "balanced"},
		"gpt-small", "gpt-normal", "gpt-large", "gpt-normal")
	enableStepPresets(t)
	suffix := workflowTestSuffix()
	ddl := func(sql string) {
		t.Helper()
		if err := testutil.ExecDDL(context.Background(), testPool, sql); err != nil {
			t.Fatal(err)
		}
	}
	fn, trigger := "reject_step_token_"+suffix, "reject_step_token_"+suffix
	ddl("CREATE FUNCTION " + fn + "() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.agent_id = '" + fx.AgentID + "'::uuid THEN RAISE EXCEPTION 'fixture token failure'; END IF; RETURN NEW; END $$")
	ddl("CREATE TRIGGER " + trigger + " BEFORE INSERT ON task_token FOR EACH ROW EXECUTE FUNCTION " + fn + "()")
	t.Cleanup(func() {
		ddl("DROP TRIGGER " + trigger + " ON task_token")
		ddl("DROP FUNCTION " + fn + "()")
	})
	updateIssueForTest(t, fx.IssueID, map[string]any{"status": "in_progress"}).Want(http.StatusOK)
	claim := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+fx.RuntimeID+"/tasks/claim", nil), "runtimeId", fx.RuntimeID)
	claim.Header.Set("X-Client-Capabilities", protocol.DaemonCapabilityWorkflowStatusRulesV1)
	w := httptest.NewRecorder()
	testHandler.ClaimTaskByRuntime(w, claim)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("failed delivery status = %d: %s", w.Code, w.Body.String())
	}
	var n int
	if err := testPool.QueryRow(t.Context(), "SELECT count(*) FROM agent_task_run_preset_attempt a JOIN agent_task_queue q ON q.id=a.task_id WHERE q.agent_id=$1", fx.AgentID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("failed delivery left %d preset labels", n)
	}
}
