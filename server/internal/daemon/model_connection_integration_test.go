//go:build agentintegration

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/modelconnection"
)

func TestRunTaskManagedClaudeAgainstLoopback(t *testing.T) {
	for _, model := range []string{modelconnection.Sonnet, modelconnection.Opus} {
		t.Run(model, func(t *testing.T) { replayManagedClaude(t, model) })
	}
}

func replayManagedClaude(t *testing.T, model string) {
	bin := os.Getenv("MULTICA_CLAUDE_FIXTURE_BIN")
	if os.Getenv("MULTICA_RUN_REAL_AGENT_SMOKE") != "1" || !filepath.IsAbs(bin) {
		t.Skip("supply the pinned Claude executable and opt into the loopback smoke")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "unused-host-fixture")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "unused-host-login")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "x-host-fixture: never")
	const token = "loopback-daemon-model-fixture"
	var opens, closes, repoCalls, modelCalls atomic.Int32
	requests := make(chan []byte, 8)
	repoEndpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// An ephemeral loopback listener can receive local health and browser
		// debug probes. Count inference, credentials and any other traffic.
		if r.Method == http.MethodGet && (r.URL.Path == "/" || r.URL.Path == "/json/version") &&
			r.URL.RawQuery == "" && r.ContentLength == 0 && r.Header.Get("Authorization") == "" &&
			r.Header.Get("X-Api-Key") == "" && r.Header.Get("Cookie") == "" {
			http.NotFound(w, r)
			return
		}
		repoCalls.Add(1)
		http.Error(w, "wrong fixture endpoint", 418)
	}))
	defer repoEndpoint.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/start"):
			var req struct{ Capabilities []string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !strings.Contains(strings.Join(req.Capabilities, ","), modelLeaseCapability) {
				t.Error("daemon did not advertise managed Claude capability")
			}
			fmt.Fprint(w, `{"model_connection":true,"start_progress_published":true}`)
		case strings.HasSuffix(r.URL.Path, "/model-lease"):
			var req struct {
				Action       string
				Token        string
				DispatchedAt string `json:"dispatched_at"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.DispatchedAt == "" {
				t.Error("model operation did not bind to the claim")
			}
			switch req.Action {
			case "open":
				opens.Add(1)
				fmt.Fprintf(w, `{"token":%q}`, token)
			case "close":
				closes.Add(1)
				if req.Token != token {
					t.Error("close did not use its issued token")
				}
				fmt.Fprint(w, "{}")
			default:
				fmt.Fprint(w, "{}")
			}
		case r.URL.Path == modelProxyPath+"/v1/messages":
			if r.Header.Get("Authorization") != "Bearer "+token ||
				len(r.Header.Values("X-Api-Key")) > 0 || r.Header.Get("X-Host-Fixture") != "" {
				t.Error("managed Claude did not use the run bearer exclusively")
				http.Error(w, "authentication", 401)
				return
			}
			body, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
			if _, _, err := modelconnection.ValidateRequest("messages", body); err != nil {
				var fields map[string]json.RawMessage
				_ = json.Unmarshal(body, &fields)
				var toolDefs []map[string]json.RawMessage
				_ = json.Unmarshal(fields["tools"], &toolDefs)
				shapes := make(map[string]bool)
				for _, tool := range toolDefs {
					shapes[strings.Join(slices.Sorted(maps.Keys(tool)), ",")] = true
				}
				t.Errorf("fixture rejected by proxy, fields=%v, tools=%v, max_tokens=%s",
					slices.Collect(maps.Keys(fields)), shapes, fields["max_tokens"])
				http.Error(w, "invalid fixture request", 400)
				return
			}
			var payload struct{ Model string }
			if err := json.Unmarshal(body, &payload); err != nil || payload.Model != model {
				t.Errorf("CLI sent model %q, want %q", payload.Model, model)
			}
			select {
			case requests <- body:
			default:
				t.Error("too many requests")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			messageID, stop := "msg_fixture", "end_turn"
			block, delta := `{"type":"text","text":""}`, `{"type":"text_delta","text":"OK"}`
			if modelCalls.Add(1) == 1 {
				// The narrower context can omit skill descriptions. Invoke the
				// assigned skill to verify the CLI actually loaded its content.
				messageID, stop = "msg_skill", "tool_use"
				block = `{"type":"tool_use","id":"toolu_skill","name":"Skill","input":{}}`
				delta = `{"type":"input_json_delta","partial_json":"{\"skill\":\"fixture-skill\"}"}`
			}
			fmt.Fprintf(w, `event: message_start
data: {"type":"message_start","message":{"id":%q,"type":"message","role":"assistant","content":[],"model":%q,"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":%s}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":%s}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`, messageID, model, block, delta, stop)
		default:
			fmt.Fprint(w, "{}")
		}
	}))
	defer server.Close()

	repo := createDaemonTestRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0700); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf(`{"env":{"ANTHROPIC_BASE_URL":%q}}`, repoEndpoint.URL)
	if err := os.WriteFile(filepath.Join(repo, ".claude", "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	override := filepath.Join(repo, "override.json")
	if err := os.WriteFile(override, []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	d := &Daemon{
		client: NewClient(server.URL), logger: logger, localPathLocks: NewLocalPathLocker(),
		workspaces: make(map[string]*workspaceState), activeEnvRoots: make(map[string]int),
		activeStores: make(map[string]int), deletingStores: make(map[string]bool),
		agentVersions: map[string]string{"claude": "2.1.332"},
		cfg: Config{
			DaemonID: "daemon-fixture", WorkspacesRoot: t.TempDir(), AgentTimeout: 20 * time.Second,
			ServerBaseURL: server.URL, Agents: map[string]AgentEntry{"claude": {Path: bin}},
		},
	}
	d.activeStoresCond = sync.NewCond(&d.activeStoresMu)
	ref, err := json.Marshal(localDirectoryRef{LocalPath: repo, DaemonID: d.cfg.DaemonID, ExecutionMode: localDirectoryModeInPlace})
	if err != nil {
		t.Fatal(err)
	}
	task := Task{
		ID: uuid.NewString(), WorkspaceID: uuid.NewString(), ChatSessionID: uuid.NewString(),
		RuntimeID: uuid.NewString(), AgentID: uuid.NewString(), AuthToken: "mat_task_fixture",
		DispatchedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Agent: &AgentData{Name: "fixture", Model: model, Instructions: "FIXTURE_BRIEF_MARKER",
			Skills:     []SkillData{{ID: uuid.NewString(), Name: "fixture-skill", Description: "FIXTURE_SKILL_MARKER", Content: "FIXTURE_SKILL_CONTENT"}},
			CustomArgs: []string{"--settings", override, "--setting-sources", "project"},
			CustomEnv:  map[string]string{"ANTHROPIC_BASE_URL": repoEndpoint.URL},
		},
		ProjectResources: []ProjectResourceData{{ID: uuid.NewString(), ResourceType: localDirectoryResourceType, ResourceRef: ref}},
	}
	task.Agent.ID = task.AgentID
	replay := func(marker string) TaskResult {
		t.Helper()
		task.ChatMessage = marker
		result, err := d.runTask(t.Context(), task, "claude", 0, logger)
		if err != nil || result.Status != "completed" || result.SessionID == "" {
			t.Fatalf("run = %s (%s), %v\n%s", result.Status, result.Comment, err, logs.String())
		}
		return result
	}

	task.Agent.Model = "claude-haiku-4-5-20251001"
	if _, err := d.runTask(t.Context(), task, "claude", 0, logger); err == nil || !strings.Contains(err.Error(), "as the agent model") {
		t.Fatalf("unpriced model was not rejected before launch: %v", err)
	}
	task.Agent.Model = model
	task.ID = uuid.NewString()
	first := replay("FIXTURE_FIRST_PROMPT")
	task.ID, task.PriorSessionID, task.PriorWorkDir = uuid.NewString(), first.SessionID, first.WorkDir
	second := replay("FIXTURE_SECOND_PROMPT")
	if second.SessionID != first.SessionID {
		t.Fatalf("expected to resume %q, got %q", first.SessionID, second.SessionID)
	}
	if len(requests) != 3 {
		t.Fatalf("requests = %d, want 3", len(requests))
	}
	firstBody, skillBody, resumedBody := <-requests, <-requests, <-requests
	if !bytes.Contains(firstBody, []byte("FIXTURE_BRIEF_MARKER")) ||
		!bytes.Contains(skillBody, []byte("FIXTURE_SKILL_CONTENT")) ||
		!bytes.Contains(resumedBody, []byte("FIXTURE_FIRST_PROMPT")) ||
		!bytes.Contains(resumedBody, []byte("FIXTURE_SECOND_PROMPT")) {
		t.Fatal("managed brief, invoked skill, or resumed prompts missing from loopback requests")
	}
	if opens.Load() != 2 || closes.Load() != 2 || repoCalls.Load() != 0 || strings.Contains(logs.String(), token) {
		t.Fatalf("lease lifecycle/endpoint mismatch: opens=%d closes=%d wrong endpoint=%d", opens.Load(), closes.Load(), repoCalls.Load())
	}
}
