package handler

import (
	"encoding/json"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/runpreset"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestDifficultyRoutingLogOnly(t *testing.T) {
	fx := newStepPresetFixture(t, "Difficulty log", map[string]string{"in_progress": ""}, "gpt-small", "gpt-normal", "gpt-large", "gpt-normal", "gpt-large")
	dbfx.Exec(t, `UPDATE issue SET title='Irreversible data deletion' WHERE id=$1`, fx.IssueID)
	task := claimStep(t, fx, "in_progress")
	if task == nil || task.Agent == nil || task.Agent.Model != "gpt-frontier" {
		t.Fatal("log-only changed dispatch")
	}
	var raw []byte
	if err := testPool.QueryRow(t.Context(), `SELECT context->'difficulty_routing' FROM agent_task_queue WHERE id=$1`, task.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var log map[string]any
	if err := json.Unmarshal(raw, &log); err != nil {
		t.Fatalf("missing routing record: %s %v", raw, err)
	}
	if log["difficulty"] != "hard" || log["rule"] != "irreversible" || log["actual_model"] != "gpt-frontier" || log["proposed_model"] != "gpt-large" || log["applied"] != false {
		t.Fatalf("record: %s", raw)
	}
}

func TestDifficultyRoutingImmutableAndRetryContext(t *testing.T) {
	fx := newStepPresetFixture(t, "Difficulty retry", map[string]string{"in_progress": ""}, "gpt-small", "gpt-normal", "gpt-large", "gpt-normal", "gpt-large")
	task := claimStep(t, fx, "in_progress")
	if task == nil {
		t.Fatal("missing claim")
	}
	id, err := util.ParseUUID(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := testHandler.Queries.GetAgentTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := testHandler.Queries.GetAgent(t.Context(), queued.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := testHandler.Queries.GetAgentRuntime(t.Context(), queued.RuntimeID)
	if err != nil {
		t.Fatal(err)
	}
	issue, err := testHandler.Queries.GetIssue(t.Context(), queued.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an inherited parent decision on a fresh retry's own task ID.
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='dispatched',context=jsonb_set(context,'{difficulty_routing}','{"run":"parent-run","difficulty":"easy"}') WHERE id=$1`, id)
	queued, err = testHandler.Queries.GetAgentTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	issue.Title = "drop the backup volume"
	if err = testHandler.recordDifficultyRouting(t.Context(), &queued, issue, agent, runtime, task); err != nil {
		t.Fatal(err)
	}
	var before, after []byte
	if err = testPool.QueryRow(t.Context(), `SELECT context FROM agent_task_queue WHERE id=$1`, id).Scan(&before); err != nil {
		t.Fatal(err)
	}
	queued.Context = before
	issue.Title = "README typo"
	if err = testHandler.recordDifficultyRouting(t.Context(), &queued, issue, agent, runtime, task); err != nil {
		t.Fatal(err)
	}
	if err = testPool.QueryRow(t.Context(), `SELECT context FROM agent_task_queue WHERE id=$1`, id).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("same run decision changed")
	}
	var out struct {
		Routing struct{ Run, Difficulty string } `json:"difficulty_routing"`
	}
	if err = json.Unmarshal(after, &out); err != nil {
		t.Fatal(err)
	}
	if out.Routing.Run != task.ID || out.Routing.Difficulty != "hard" {
		t.Fatalf("inherited decision not replaced: %s", after)
	}
}

func TestDifficultyRoutingResumedSession(t *testing.T) {
	fx := newStepPresetFixture(t, "Difficulty resume", map[string]string{"in_progress": ""}, "gpt-small", "gpt-normal", "gpt-large", "gpt-normal", "gpt-large")
	task := claimStep(t, fx, "in_progress")
	if task == nil {
		t.Fatal("no run")
	}
	id, _ := util.ParseUUID(task.ID)
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='dispatched',context=context-'difficulty_routing' WHERE id=$1`, id)
	queued, err := testHandler.Queries.GetAgentTask(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := testHandler.Queries.GetAgent(t.Context(), queued.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := testHandler.Queries.GetAgentRuntime(t.Context(), queued.RuntimeID)
	if err != nil {
		t.Fatal(err)
	}
	issue, err := testHandler.Queries.GetIssue(t.Context(), queued.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	issue.Title = "drop the backup volume"
	task.PriorSessionID = "warm-session"
	// The requested rerun may have a compatibility fresh flag even after
	// the handler safely adopts its exact source session.
	queued.ForceFreshSession = true
	if err = testHandler.recordDifficultyRouting(t.Context(), &queued, issue, agent, runtime, task); err != nil {
		t.Fatal(err)
	}
	var model, reason, tier string
	if err = testPool.QueryRow(t.Context(), `SELECT context->'difficulty_routing'->>'proposed_model',context->'difficulty_routing'->>'reason',context->'difficulty_routing'->>'proposed_tier' FROM agent_task_queue WHERE id=$1`, id).Scan(&model, &reason, &tier); err != nil {
		t.Fatal(err)
	}
	if model != "gpt-frontier" || reason != "session_affinity" || tier != "deep" {
		t.Fatalf("%s/%s/%s", model, reason, tier)
	}
}

func TestDifficultyRoutingClaudeRetryAndRerun(t *testing.T) {
	const sonnet = "custom:test:claude-sonnet-5-6"
	const opus = "custom:test:claude-opus-5-6"
	fx := newStepPresetFixture(t, "Claude difficulty", map[string]string{"in_progress": ""},
		"gpt-small", "gpt-normal", "gpt-large")
	dbfx.Exec(t, `UPDATE workspace SET settings=settings #- ARRAY['run_presets', $2::text] WHERE id=$1`, testWorkspaceID, fx.AgentID)
	dbfx.Exec(t, `UPDATE agent SET model=$2 WHERE id=$1`, fx.AgentID, sonnet)
	if err := withModelListStores(t).Put(t.Context(), fx.RuntimeID,
		[]ModelEntry{{ID: sonnet}, {ID: "other:claude-opus-5-6", Default: true}, {ID: opus}}, nil, true); err != nil {
		t.Fatal(err)
	}
	source := claimStep(t, fx, "in_progress")
	if source == nil || source.Agent.Model != sonnet {
		t.Fatal("default dispatch changed")
	}
	var defaultModel string
	dbfx.QueryRow(t, `SELECT context->'difficulty_routing'->>'proposed_model' FROM agent_task_queue WHERE id=$1`, source.ID).Scan(&defaultModel)
	if defaultModel != sonnet {
		t.Fatalf("default proposal %q, want Sonnet", defaultModel)
	}
	sourceID := parseUUID(source.ID)
	child, err := testHandler.Queries.CreateRetryTask(t.Context(), db.CreateRetryTaskParams{ID: sourceID})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := testHandler.Queries.GetAgent(t.Context(), child.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := testHandler.Queries.GetAgentRuntime(t.Context(), child.RuntimeID)
	if err != nil {
		t.Fatal(err)
	}
	issue, err := testHandler.Queries.GetIssue(t.Context(), child.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sourceStatus, sourceReason, title, model, rule string
		rerun                                                bool
	}{
		{"process failure retry", "failed", string(taskfailure.ReasonAgentProcessFailure), "Update setup", opus, "failed_attempt", false},
		{"offline retry", "failed", "runtime_offline", "Update setup", sonnet, "default", false},
		{"empty output rerun", "failed", string(taskfailure.ReasonAgentEmptyOrUnparseableOutput), "Update setup", opus, "failed_attempt", true},
		{"manual rerun of a success", "completed", "", "Update setup", sonnet, "default", true},
		{"irreversible work", "completed", "", "drop the backup volume", opus, "irreversible", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dbfx.Exec(t, `UPDATE agent_task_queue SET status=$2,failure_reason=$3 WHERE id=$1`, sourceID, tc.sourceStatus, tc.sourceReason)
			dbfx.Exec(t, `UPDATE agent_task_queue SET status='dispatched',dispatched_at=now(),
				context=context-'difficulty_routing',
				retry_of_task_id=CASE WHEN $3 THEN NULL ELSE $2::uuid END,
				rerun_of_task_id=CASE WHEN $3 THEN $2::uuid ELSE NULL END WHERE id=$1`, child.ID, sourceID, tc.rerun)
			queued, err := testHandler.Queries.GetAgentTask(t.Context(), child.ID)
			if err != nil {
				t.Fatal(err)
			}
			issue.Title = tc.title
			source.ID = uuidToString(child.ID)
			if err := testHandler.recordDifficultyRouting(t.Context(), &queued, issue, agent, runtime, source); err != nil {
				t.Fatal(err)
			}
			var model, rule string
			dbfx.QueryRow(t, `SELECT context->'difficulty_routing'->>'proposed_model',context->'difficulty_routing'->>'rule'
				FROM agent_task_queue WHERE id=$1`, child.ID).Scan(&model, &rule)
			if model != tc.model || rule != tc.rule || source.Agent.Model != sonnet {
				t.Fatalf("model=%s rule=%s launch=%s", model, rule, source.Agent.Model)
			}
		})
	}

	queued, err := testHandler.Queries.GetAgentTask(t.Context(), child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := testHandler.recordDifficultyUsage(t.Context(), queued, []TaskUsagePayload{
		{Provider: "hermes", Model: sonnet, InputTokens: 1_000, OutputTokens: 500, CacheReadTokens: 2_000, CacheWriteTokens: 100},
	}, false); err != nil {
		t.Fatal(err)
	}
	var delta float64
	var reason string
	dbfx.QueryRow(t, `SELECT (context->'difficulty_routing'->>'usd_difference')::float8,context->'difficulty_routing'->>'usd_reason'
		FROM agent_task_queue WHERE id=$1`, child.ID).Scan(&delta, &reason)
	if math.Abs(delta-0.00745) > 1e-9 || reason != "same_tokens_list_rates" {
		t.Fatalf("delta=%g reason=%s", delta, reason)
	}
}

func TestDifficultyRoutingCostEvidence(t *testing.T) {
	const actual = "claude-sonnet-5-6"
	const proposed = "claude-opus-5-6"
	tokens := TaskUsagePayload{Provider: "claude", Model: actual, OutputTokens: 100}
	for _, tc := range []struct {
		proposal string
		usage    []TaskUsagePayload
		reason   string
	}{
		{proposed, nil, "single_model_usage_unavailable"},
		{proposed, []TaskUsagePayload{tokens, tokens}, "single_model_usage_unavailable"},
		{proposed, []TaskUsagePayload{{Model: actual}}, "token_evidence_missing"},
		{"unpriced", []TaskUsagePayload{tokens}, "price_evidence_missing"},
		{"", []TaskUsagePayload{tokens}, "model_unavailable"},
		{proposed, []TaskUsagePayload{{Model: proposed, OutputTokens: 100}}, "usage_model_mismatch"},
	} {
		if delta, reason := difficultyCostDelta(actual, tc.proposal, tc.usage); delta != nil || reason != tc.reason {
			t.Errorf("expected unknown (%s), got %v (%s)", tc.reason, delta, reason)
		}
	}
}

func TestDifficultyRoutingClaimRequest(t *testing.T) {
	const sonnet = "claude-sonnet-5-6"
	const opus = "claude-opus-5-6"
	for _, tc := range []struct {
		name, description, comment, difficulty, rule, model, route, reason string
		catalog                                                            []ModelEntry
	}{
		{"description", "Delete the old database volume.", "", "hard", "irreversible", opus, "", "catalog_tier", []ModelEntry{{ID: sonnet}, {ID: opus}}},
		{"trigger comment", "Clean up host resources.", "Wipe the backups.", "hard", "irreversible", opus, "", "catalog_tier", []ModelEntry{{ID: sonnet}, {ID: opus}}},
		{"named target", "Drop the users table.", "", "hard", "irreversible", opus, "", "catalog_tier", []ModelEntry{{ID: sonnet}, {ID: opus}}},
		{"benign control", "Fix the Delete button label. Update migration docs.", "Review the label.", "medium", "default", sonnet, "", "catalog_tier", nil},
		{"empty catalog", "Drop the users table.", "", "hard", "irreversible", opus, "", "catalog_tier_fallback", nil},
		{"empty catalog custom route", "Drop the users table.", "", "hard", "irreversible", "custom:gateway/" + opus, "custom:gateway/", "catalog_tier_fallback", nil},
		{"different cached route", "Drop the users table.", "", "hard", "irreversible", "", "custom:gateway/", "catalog_tier_unavailable", []ModelEntry{{ID: opus, Default: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newSquadBriefingClaimFixture(t, t.Context(), "Difficulty "+tc.name)
			dbfx.Exec(t, `UPDATE issue SET title='Host cleanup', description=$2 WHERE id=$1`, fx.IssueID, tc.description)
			actual := tc.route + sonnet
			dbfx.Exec(t, `UPDATE agent SET model=$2, instructions='Never destroy backups.' WHERE id=$1`, fx.AgentID, actual)
			if tc.catalog != nil {
				if err := withModelListStores(t).Put(t.Context(), fx.RuntimeID, tc.catalog, nil, true); err != nil {
					t.Fatal(err)
				}
			}
			cols := testutil.Cols{"runtime_id": fx.RuntimeID, "issue_id": fx.IssueID}
			if tc.comment != "" {
				cols["trigger_comment_id"] = dbfx.Comment(t, fx.IssueID, tc.comment)
			}
			id := dbfx.Task(t, fx.AgentID, cols)
			req := withURLParam(newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+fx.RuntimeID+"/tasks/claim", nil), "runtimeId", fx.RuntimeID)
			var resp struct {
				Task *AgentTaskResponse `json:"task"`
			}
			testutil.Call(t, testHandler.ClaimTaskByRuntime, req).Want(http.StatusOK).JSON(&resp)
			if resp.Task == nil || resp.Task.ID != id || resp.Task.Agent == nil || resp.Task.Agent.Model != actual {
				t.Fatalf("expected a Sonnet claim for task %s: %+v", id, resp.Task)
			}
			var difficulty, rule, model, reason string
			var applied bool
			dbfx.QueryRow(t, `SELECT context->'difficulty_routing'->>'difficulty',
				context->'difficulty_routing'->>'rule', context->'difficulty_routing'->>'proposed_model',
				context->'difficulty_routing'->>'reason', (context->'difficulty_routing'->>'applied')::boolean
				FROM agent_task_queue WHERE id=$1`, id).Scan(&difficulty, &rule, &model, &reason, &applied)
			if difficulty != tc.difficulty || rule != tc.rule || model != tc.model || reason != tc.reason || applied {
				t.Fatalf("got %s/%s/%q/%s applied=%t, want %s/%s/%q/%s applied=false",
					difficulty, rule, model, reason, applied, tc.difficulty, tc.rule, tc.model, tc.reason)
			}
			if tc.reason == "catalog_tier_fallback" {
				queued, err := testHandler.Queries.GetAgentTask(t.Context(), parseUUID(id))
				if err != nil {
					t.Fatal(err)
				}
				if err := testHandler.recordDifficultyUsage(t.Context(), queued, []TaskUsagePayload{
					{Provider: "hermes", Model: actual, InputTokens: 1000, OutputTokens: 500, CacheReadTokens: 2000, CacheWriteTokens: 100},
				}, false); err != nil {
					t.Fatal(err)
				}
				var delta float64
				var usdReason string
				dbfx.QueryRow(t, `SELECT (context->'difficulty_routing'->>'usd_difference')::float8,
					context->'difficulty_routing'->>'usd_reason' FROM agent_task_queue WHERE id=$1`, id).Scan(&delta, &usdReason)
				if math.Abs(delta-0.00745) > 1e-9 || usdReason != "same_tokens_list_rates" {
					t.Fatalf("delta=%g reason=%s", delta, usdReason)
				}
			}
		})
	}
}

func TestDifficultyRoutingCodexCandidate(t *testing.T) {
	for _, scenario := range []struct {
		name, provider, model, title, want string
	}{
		{"hard", "codex", "gpt-6.2-sol", "Fix a migration", "gpt-6.3-astra"},
		{"same route", "codex", "oai/gpt-6.2-sol", "Fix a deadlock", "oai/gpt-6.3-astra"},
		{"medium", "codex", "gpt-6.2-sol", "Add a command", ""},
		{"easy", "codex", "gpt-6.2-sol", "Fix a README typo", ""},
		{"non-Codex reviewer", "claude", "claude-sonnet-5-6", "Review a migration", ""},
		{"different model lab", "codex", "claude-sonnet-5-6", "Review a migration", ""},
		{"already Astra", "codex", "gpt-6.3-astra", "Fix a deadlock", ""},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			work, _ := runpreset.Difficulty(scenario.title, "", "", false)
			if got := difficultyCodexCandidate(scenario.provider, scenario.model, work); got != scenario.want {
				t.Fatalf("candidate = %q, want %q", got, scenario.want)
			}
		})
	}
}

func TestDifficultyRoutingAstraClaim(t *testing.T) {
	const sol = "gpt-6.2-sol"
	const astra = "gpt-6.3-astra"
	for _, tt := range []struct {
		name, title, provider, want, reason string
		enabled, catalog                    bool
	}{
		{"hard", "Fix a deadlock", "codex", astra, "astra_selected", true, true},
		{"easy", "README typo", "codex", sol, "configured_preset", true, true},
		{"medium", "Add a command", "codex", sol, "configured_preset", true, true},
		{"off", "Fix a deadlock", "codex", sol, "astra_switch_off", false, true},
		{"catalog missing Astra", "Fix a deadlock", "codex", sol, "astra_unavailable", true, false},
		{"review stays Anthropic", "Review a migration", "claude", "claude-sonnet-5-6", "preset_lab_mismatch", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			models := []string{sol}
			if tt.catalog {
				models = append(models, astra)
			}
			fx := newStepPresetFixture(t, tt.name, map[string]string{"in_progress": ""}, sol, sol, astra, models...)
			base := sol
			if tt.provider == "claude" {
				base = "claude-sonnet-5-6"
			}
			dbfx.Exec(t, `UPDATE agent SET model=$2, thinking_level='high' WHERE id=$1`, fx.AgentID, base)
			dbfx.Exec(t, `UPDATE agent_runtime SET provider=$2 WHERE id=$1`, fx.RuntimeID, tt.provider)
			dbfx.Exec(t, `UPDATE issue SET title=$2 WHERE id=$1`, fx.IssueID, tt.title)
			dbfx.Exec(t, `UPDATE workspace SET settings=settings || jsonb_build_object('difficulty_astra',$2::boolean) WHERE id=$1`, testWorkspaceID, tt.enabled)
			t.Cleanup(func() {
				dbfx.Exec(t, `UPDATE workspace SET settings=settings-'difficulty_astra' WHERE id=$1`, testWorkspaceID)
			})
			task := claimStep(t, fx, "in_progress")
			if task == nil || task.Agent == nil {
				t.Fatal("missing task")
			}
			if task.Agent.Model != tt.want {
				t.Fatalf("launch model = %q, want %q", task.Agent.Model, tt.want)
			}
			var reason string
			dbfx.QueryRow(t, `SELECT context->'difficulty_routing'->>'reason' FROM agent_task_queue WHERE id=$1`, task.ID).Scan(&reason)
			if reason != tt.reason {
				t.Fatalf("routing reason = %q, want %q", reason, tt.reason)
			}
			if tt.want != astra {
				if task.RoutedModelFallback != "" {
					t.Fatalf("unexpected fallback %q", task.RoutedModelFallback)
				}
				return
			}
			if task.RoutedModelFallback != sol {
				t.Fatalf("fallback model = %q, want Sol", task.RoutedModelFallback)
			}
			id, _ := util.ParseUUID(task.ID)
			queued, err := testHandler.Queries.GetAgentTask(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if err := testHandler.recordDifficultyUsage(t.Context(), queued, []TaskUsagePayload{
				{Provider: "codex", Model: sol, InputTokens: 1_000},
			}, true); err != nil {
				t.Fatal(err)
			}
			var model string
			dbfx.QueryRow(t, `SELECT context->'difficulty_routing'->>'reason', context->'difficulty_routing'->>'actual_model'
				FROM agent_task_queue WHERE id=$1`, task.ID).Scan(&reason, &model)
			if reason != "astra_rejected" || model != sol {
				t.Fatalf("fallback routing: reason=%q model=%q", reason, model)
			}
		})
	}
}

func TestDifficultyRoutingResumeStepPreset(t *testing.T) {
	enableStepPresets(t)
	for _, tc := range []struct {
		name, preset, model string
		enabled, preserve   bool
	}{
		{"Deep with switch on", "deep", "gpt-large", true, false},
		{"Deep with switch off", "deep", "gpt-large", false, false},
		{"no preset after switch off", "", "gpt-frontier", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newStepPresetFixture(t, tc.name, map[string]string{"in_progress": "", "in_review": tc.preset},
				"gpt-small", "gpt-normal", "gpt-large", "gpt-normal", "gpt-large")
			dbfx.Exec(t, `UPDATE agent_runtime SET provider='codex' WHERE id=$1`, fx.RuntimeID)
			dbfx.Exec(t, `UPDATE workspace SET settings=settings || '{"difficulty_astra":true}' WHERE id=$1`, testWorkspaceID)
			t.Cleanup(func() {
				dbfx.Exec(t, `UPDATE workspace SET settings=settings-'difficulty_astra' WHERE id=$1`, testWorkspaceID)
			})
			first := claimStep(t, fx, "in_progress")
			if first == nil || !first.CodexDifficultyRouting {
				t.Fatal("expected a routed first run")
			}
			dbfx.Exec(t, `UPDATE agent_task_queue SET session_id='warm-session',work_dir='/work',started_at=now() WHERE id=$1`, first.ID)
			if !tc.enabled {
				dbfx.Exec(t, `UPDATE workspace SET settings=settings-'difficulty_astra' WHERE id=$1`, testWorkspaceID)
			}
			next := claimStep(t, fx, "in_review")
			if next == nil || next.Agent == nil || next.PriorSessionID != "warm-session" {
				t.Fatal("expected the step to resume the routed session")
			}
			if next.Agent.Model != tc.model || next.CodexDifficultyRouting != tc.preserve {
				t.Fatalf("model=%q preserve=%t, want %q/%t", next.Agent.Model, next.CodexDifficultyRouting, tc.model, tc.preserve)
			}
			if tc.preserve {
				id, _ := util.ParseUUID(next.ID)
				queued, err := testHandler.Queries.GetAgentTask(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if err := testHandler.recordDifficultyUsage(t.Context(), queued, nil, true); err != nil {
					t.Fatal(err)
				}
				var reason, fallback string
				dbfx.QueryRow(t, `SELECT context->'difficulty_routing'->>'reason', context->'difficulty_routing'->>'fallback_model'
					FROM agent_task_queue WHERE id=$1`, next.ID).Scan(&reason, &fallback)
				if reason != "session_model_rejected" || fallback != tc.model {
					t.Fatalf("resume fallback: reason=%q model=%q", reason, fallback)
				}
			}
		})
	}
}

func TestDifficultyRoutingHourlyCheck(t *testing.T) {
	at := time.Date(2042, 3, 1, 14, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, difficulty, reason, model string
	}{
		{"silent fallback", "hard", "astra_selected", "gpt-6.2-sol"},
		{"normal Astra", "medium", "preset_not_configured", "gpt-6.3-astra"},
		{"hard Astra", "hard", "astra_selected", "gpt-6.3-astra"},
		{"known fallback", "hard", "astra_rejected", "gpt-6.2-sol"},
		{"resume control", "easy", "session_affinity", "gpt-6.3-astra"},
	} {
		fx := newStepPresetFixture(t, tc.name, map[string]string{"in_progress": ""}, "gpt-small", "gpt-normal", "gpt-large", "gpt-normal")
		task := claimStep(t, fx, "in_progress")
		if task == nil {
			t.Fatal("missing claim")
		}
		dbfx.Exec(t, `UPDATE agent_task_queue SET completed_at=$2, context=jsonb_set(context,'{difficulty_routing}',
			jsonb_build_object('astra_enabled',true,'difficulty',$3::text,'reason',$4::text))
			WHERE id=$1`, task.ID, at.Add(-time.Minute), tc.difficulty, tc.reason)
		dbfx.Exec(t, `INSERT INTO task_usage (task_id,provider,model,input_tokens) VALUES ($1,'codex',$2,100)`, task.ID, tc.model)
	}
	count, err := testHandler.CheckDifficultyModels(t.Context(), at)
	if err != nil || count != 2 {
		t.Fatalf("model check reported %d anomalies, want 2: %v", count, err)
	}
}
