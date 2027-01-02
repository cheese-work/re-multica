package handler

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/agent"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestClaimCompaction(t *testing.T) {
	if testHandler == nil {
		t.Skip("requires database")
	}
	for _, provider := range []string{"claude", "codex"} {
		for _, path := range []string{"settings", "order", "preset", "rerun"} {
			t.Run(provider+"/"+path, func(t *testing.T) {
				fx := newStepPresetFixture(t, "Compact "+provider+path, map[string]string{"in_progress": "deep"}, "gpt-small", "gpt-normal", "gpt-large", "gpt-large")
				ctx := t.Context()
				rid, aid := util.MustParseUUID(fx.RuntimeID), util.MustParseUUID(fx.AgentID)
				dbfx.Exec(t, "UPDATE agent_runtime SET provider=$2 WHERE id=$1", fx.RuntimeID, provider)
				rt, err := testHandler.Queries.GetAgentRuntime(ctx, rid)
				if err != nil {
					t.Fatal(err)
				}
				rt.Metadata = json.RawMessage(`{"version":"2.1.221"}`)
				cols := testutil.Cols{"issue_id": fx.IssueID, "runtime_id": fx.RuntimeID, "status": "dispatched", "dispatched_at": testutil.Raw("now()")}
				switch path {
				case "preset":
					enableStepPresets(t)
					cols["workflow_step"] = "in_progress"
				case "rerun":
					cols["rerun_of_task_id"] = dbfx.Task(t, fx.AgentID, testutil.Cols{"runtime_id": fx.RuntimeID, "issue_id": fx.IssueID, "status": "failed", "session_id": "healthy", "started_at": testutil.Raw("now()-interval '10 minutes'"), "completed_at": testutil.Raw("now()-interval '9 minutes'")})
				case "order":
					dbfx.InsertNoID(t, "agent_runtime_pool_member", testutil.Cols{"agent_id": fx.AgentID, "workspace_id": testWorkspaceID, "runtime_id": fx.RuntimeID, "position": 0}, "agent_id=$1", fx.AgentID)
				}
				id := dbfx.Task(t, fx.AgentID, cols)
				task, err := testHandler.Queries.GetAgentTask(ctx, util.MustParseUUID(id))
				if err != nil {
					t.Fatal(err)
				}
				req := newDaemonTokenRequest("POST", "/claim", nil, testWorkspaceID, "compaction")
				req.Header.Set("X-Client-Capabilities", "codex-compaction-guard-v1,workflow-status-rules-v1")
				for _, v := range []string{"", "270000", "150000", "200k"} {
					args := []string{"--verbose"}
					limit := "200000"
					if v == "150000" {
						limit = v
					}
					pair := func(s string) []string {
						if provider == "codex" {
							return []string{"-c", "model_auto_compact_token_limit=" + s}
						}
						return []string{"--autocompact", s}
					}
					want := append(slices.Clone(args), pair(limit)...)
					if v != "" {
						args = append(args, pair(v)...)
					}
					raw, _ := json.Marshal(args)
					if path == "order" {
						dbfx.Exec(t, "UPDATE agent_runtime_pool_member SET custom_args=$2 WHERE agent_id=$1", fx.AgentID, raw)
						if _, err := testHandler.Queries.ApplyFallbackEntryToAgent(ctx, db.ApplyFallbackEntryToAgentParams{AgentID: aid, RuntimeID: rid}); err != nil {
							t.Fatal(err)
						}
					} else {
						dbfx.Exec(t, "UPDATE agent SET custom_args=$2 WHERE id=$1", fx.AgentID, raw)
					}
					resp, _, _, _, _, failure := testHandler.buildClaimedTaskResponse(req, &task, rt, fx.RuntimeID, testWorkspaceID)
					if failure != nil {
						t.Fatalf("claim: %+v", failure)
					}
					if path == "preset" && resp.Agent.Model != "gpt-large" {
						t.Fatalf("preset not applied: %s", resp.Agent.Model)
					}
					if path == "rerun" && resp.PriorSessionID != "healthy" {
						t.Fatal("did not resume")
					}
					if !slices.Equal(resp.Agent.CustomArgs, want) {
						t.Errorf("%q: got %q want %q", v, resp.Agent.CustomArgs, want)
					}
				}
			})
		}
	}
}
func TestCompactionProviderCoverage(t *testing.T) {
	classified := strings.Fields("claude codex antigravity codearts codebuddy cursor devin dim dsh grok hermes kimi kiro mcode omp openclaw opencode pi qoder qoderclicn qwen qwenpaw reasonix traecli zcode amp copilot deveco droid muse museapp zeroclaw")
	providers := slices.Clone(agent.SupportedTypes)
	for _, r := range agent.BuiltinRuntimes {
		providers = append(providers, r.ID)
	}
	for _, p := range providers {
		if !slices.Contains(classified, p) {
			t.Errorf("classify %s and test its compaction rule", p)
		}
	}
}

func TestCompactionArgs(t *testing.T) {
	const key = "model_auto_compact_token_limit="
	for _, tc := range []struct {
		provider   string
		args, want []string
		legacy     bool
		limit      int
	}{
		{"codex", nil, []string{"-c", key + "200000"}, false, 200_000},
		{"claude", nil, []string{"--autocompact", "200000"}, false, 200_000},
		{"codex", nil, []string{"-c", key + "270000"}, true, 270_000},
		{"codex", []string{"-c", key + "280000"}, []string{"-c", key + "280000"}, true, 280_000},
		{"claude", []string{"--autocompact=0", "--verbose", "--autocompact", "150k"}, []string{"--verbose", "--autocompact", "150000"}, false, 150_000},
		{"codex", []string{"-c", "other=true", "--config=" + key + "100k", "-c" + key + "bad"}, []string{"-c", "other=true", "-c", key + "100000"}, false, 100_000},
		{"other", []string{"--verbose"}, []string{"--verbose"}, false, 0},
	} {
		before := slices.Clone(tc.args)
		got, limit := compactionArgs(tc.provider, tc.args, !tc.legacy)
		if limit != tc.limit {
			t.Errorf("%s %q: effective limit = %d, want %d", tc.provider, before, limit, tc.limit)
		}
		if !slices.Equal(got, tc.want) || !slices.Equal(before, tc.args) {
			t.Errorf("%s %q -> %q, want %q", tc.provider, before, got, tc.want)
		}
	}
}

func TestClaudeCompactionFlagValues(t *testing.T) {
	data, err := os.ReadFile("../../pkg/agent/testdata/claude_compaction.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Value     string
		Effective int
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(strconv.Quote(tc.Value), func(t *testing.T) {
			args := []string{"--autocompact=" + tc.Value, "--autocompact", tc.Value, "--autocompact", "--verbose"}
			got, limit := compactionArgs("claude", args, true)
			want := []string{"--verbose", "--autocompact", strconv.Itoa(tc.Effective)}
			if limit != tc.Effective || !slices.Equal(got, want) {
				t.Errorf("got %q at %d tokens, want %q at %d tokens", got, limit, want, tc.Effective)
			}
		})
	}
}

func TestClaudeRuntimeSupportsAutocompact(t *testing.T) {
	for _, tc := range []struct {
		metadata string
		want     bool
	}{
		{`{}`, false},
		{`{"version":"unknown"}`, false},
		{`{"version":"2.1.220"}`, false},
		{`{"version":"2.1.221"}`, true},
		{`{"version":"2.1.358"}`, true},
	} {
		got := claudeRuntimeSupportsAutocompact(json.RawMessage(tc.metadata))
		if got != tc.want {
			t.Errorf("metadata %s: got %v, want %v", tc.metadata, got, tc.want)
		}
		args, limit := compactionArgs("claude", []string{"--verbose", "--autocompact", "150000"}, got)
		if !got && (!slices.Equal(args, []string{"--verbose"}) || limit != 0) {
			t.Errorf("unsupported CLI: args %q, limit %d", args, limit)
		}
	}
}

func TestAgentCompactionLimit(t *testing.T) {
	runtimeID := dbfx.Runtime(t, "agent compaction limit", testutil.Cols{
		"provider": "codex",
		"metadata": []byte(`{"capabilities":["codex-compaction-guard-v1"]}`),
	})
	agentID := dbfx.Agent(t, "agent compaction limit", runtimeID, testutil.Cols{
		"custom_args": []byte(`["-c","model_auto_compact_token_limit=280000"]`),
	})
	var resp AgentResponse
	testutil.Call(t, testHandler.GetAgent, withURLParam(newRequest(http.MethodGet, "/api/agents/"+agentID, nil), "id", agentID)).Want(http.StatusOK).JSON(&resp)
	if resp.CompactionLimit != 200_000 || !slices.Equal(resp.CustomArgs, []string{"-c", "model_auto_compact_token_limit=280000"}) {
		t.Errorf("effective threshold = %d, stored arguments = %q", resp.CompactionLimit, resp.CustomArgs)
	}
}
