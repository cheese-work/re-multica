package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// setupServer is an in-memory server with one source workspace ("src") whose
// agents mention each other, and any workspaces setup creates.
type setupServer struct {
	mu            sync.Mutex
	next          int
	workspaces    []map[string]any
	rows          map[string][]map[string]any // "<workspace>/<kind>" -> rows
	members       map[string][]map[string]any
	runtimeStatus string
	checkStatus   string
	checkComment  map[string]any
	failSquads    bool
	writes        int
}

func newSetupServer(t *testing.T) *setupServer {
	t.Helper()
	s := &setupServer{
		runtimeStatus: "online",
		checkStatus:   "done",
		checkComment:  map[string]any{"author_type": "agent", "content": "READY"},
		workspaces:    []map[string]any{{"id": "ws-src", "name": "Source", "slug": "src", "context": "Private notes"}},
		members: map[string][]map[string]any{"squad-old": {
			{"member_type": "agent", "member_id": "agent-old-1", "role": "leader"},
			{"member_type": "agent", "member_id": "agent-old-2", "role": "Builds"},
			{"member_type": "member", "member_id": "someone-else", "role": "Approves"},
		}},
	}
	agent := func(id, name, instructions string) map[string]any {
		return map[string]any{
			"id": id, "name": name, "instructions": instructions, "runtime_id": "rt-old", "model": "model-a",
			"permission_mode": "public_to", "invocation_targets": []any{map[string]any{"target_type": "workspace", "target_id": "ws-src"}},
			"skills": []any{
				map[string]any{"id": "skill-old", "name": "review", "enabled": true},
				map[string]any{"id": "skill-off", "name": "unused", "enabled": false},
			},
		}
	}
	lead := agent("agent-old-1", "Lead", "Ask [@Dev](mention://agent/agent-old-2).")
	lead["has_custom_env"] = true
	s.rows = map[string][]map[string]any{
		"ws-src/agents": {lead, agent("agent-old-2", "Dev", "Report to [@Lead](mention://agent/agent-old-1).")},
		"ws-src/skills": {{"id": "skill-old", "name": "review", "content": "Check it.", "files": []any{map[string]any{"path": "a.md", "content": "A"}}}},
		"ws-src/squads": {{"id": "squad-old", "name": "Delivery", "leader_id": "agent-old-1", "handoff_mode": "direct", "instructions": "Start with [@Lead](mention://agent/agent-old-1)."}},
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_TOKEN", "mul_test")
	t.Setenv("MULTICA_WORKSPACE_ID", "ws-src")
	old := workspaceSetupPollInterval
	workspaceSetupPollInterval = time.Millisecond
	t.Cleanup(func() { workspaceSetupPollInterval = old })
	return s
}

func (s *setupServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ws := r.Header.Get("X-Workspace-ID")
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/"), "/")
	kind := parts[0]
	var body map[string]any
	if r.Method != http.MethodGet {
		s.writes++
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }

	switch {
	case kind == "me":
		reply(map[string]any{"id": "me"})
	case kind == "runtimes":
		id := "rt-old"
		if ws != "ws-src" {
			id = "rt-" + ws
		}
		reply([]any{map[string]any{"id": id, "daemon_id": "d1", "provider": "claude", "name": "Laptop", "status": s.runtimeStatus, "owner_id": "me"}})
	case kind == "workspaces" && r.Method == http.MethodPost:
		body["id"] = "ws-" + body["slug"].(string)
		s.workspaces = append(s.workspaces, body)
		reply(body)
	case kind == "workspaces" && len(parts) == 1:
		reply(s.workspaces)
	case kind == "workspaces":
		reply(s.workspaces[0])
	case len(parts) == 3 && parts[2] == "members":
		if r.Method == http.MethodPost {
			s.members[parts[1]] = append(s.members[parts[1]], body)
		}
		reply(s.members[parts[1]])
	case len(parts) == 3 && parts[2] == "comments":
		reply([]any{s.checkComment})
	case r.Method == http.MethodPost:
		if kind == "squads" && s.failSquads {
			http.Error(w, `{"error":"squads are down"}`, http.StatusInternalServerError)
			return
		}
		s.next++
		body["id"] = fmt.Sprintf("%s-new-%d", kind, s.next)
		if kind == "issues" {
			body["identifier"], body["status"] = "NEW-1", s.checkStatus
		}
		if kind == "squads" {
			s.members[body["id"].(string)] = []map[string]any{{"member_type": "agent", "member_id": body["leader_id"], "role": "leader"}}
		}
		s.rows[ws+"/"+kind] = append(s.rows[ws+"/"+kind], body)
		reply(body)
	case len(parts) == 1:
		rows := s.rows[ws+"/"+kind]
		if rows == nil {
			rows = []map[string]any{}
		}
		reply(rows)
	default:
		for _, row := range s.rows[ws+"/"+kind] {
			if row["id"] == parts[1] {
				for k, v := range body {
					row[k] = v
				}
				reply(row)
				return
			}
		}
		http.NotFound(w, r)
	}
}

func runSetupForTest(t *testing.T, args ...string) error {
	t.Helper()
	cmd := &cobra.Command{Use: "setup", RunE: runWorkspaceSetup, SilenceErrors: true, SilenceUsage: true}
	cmd.Flags().String("server-url", "", "")
	cmd.Flags().String("workspace-id", "", "")
	cmd.Flags().String("profile", "", "")
	registerWorkspaceSetupFlags(cmd)
	cmd.SetArgs(append([]string{"--from", "src", "--name", "New", "--slug", "new"}, args...))
	return cmd.Execute()
}

func (s *setupServer) assertComplete(t *testing.T) {
	t.Helper()
	agents, skills, squads := s.rows["ws-new/agents"], s.rows["ws-new/skills"], s.rows["ws-new/squads"]
	if len(agents) != 2 || len(skills) != 1 || len(squads) != 1 {
		t.Fatalf("agents=%d skills=%d squads=%d, want 2, 1, 1", len(agents), len(skills), len(squads))
	}
	for i, a := range agents {
		other := agents[1-i]["id"].(string)
		if got := a["instructions"].(string); !strings.Contains(got, "mention://agent/"+other+")") {
			t.Errorf("agent %v mentions %q, want its new teammate %s", a["name"], got, other)
		}
		if a["runtime_id"] != "rt-ws-new" || a["model"] != "model-a" || a["permission_mode"] != "public_to" {
			t.Errorf("agent %v settings = %v", a["name"], a)
		}
		if ids, _ := a["skill_ids"].([]any); len(ids) != 1 || ids[0] != skills[0]["id"] {
			t.Errorf("agent %v skill_ids = %v, want only the enabled skill", a["name"], a["skill_ids"])
		}
	}
	if members := s.members[squads[0]["id"].(string)]; len(members) != 2 {
		t.Errorf("squad members = %v, want the two agents", members)
	}
	if raw, _ := json.Marshal([]any{agents, squads}); strings.Contains(string(raw), "-old") {
		t.Errorf("source IDs leaked into the new workspace: %s", raw)
	}
}

func TestWorkspaceSetupCopiesTeam(t *testing.T) {
	s := newSetupServer(t)
	if err := runSetupForTest(t); err != nil {
		t.Fatal(err)
	}
	if project, present := s.rows["ws-new/issues"][0]["project_id"]; !present || project != nil {
		t.Fatalf("check issue must explicitly select no project: %v", s.rows["ws-new/issues"][0])
	}
	s.assertComplete(t)
	if got := s.workspaces[1]["context"]; got != nil {
		t.Errorf("context = %v, want it copied only with --copy-context", got)
	}
	if got := s.rows["ws-new/issues"][0]["assignee_id"]; got != s.rows["ws-new/agents"][0]["id"] {
		t.Errorf("check issue assignee = %v, want the new squad leader", got)
	}
}

func TestWorkspaceSetupCopiesReadableEmptySquadInstructions(t *testing.T) {
	s := newSetupServer(t)
	source := s.rows["ws-src/squads"][0]
	source["instructions"] = ""
	source["instructions_redacted"] = false

	if err := runSetupForTest(t, "--no-check"); err != nil {
		t.Fatal(err)
	}
	if got := s.rows["ws-new/squads"][0]["instructions"]; got != "" {
		t.Fatalf("copied instructions = %v, want empty", got)
	}
}

func TestWorkspaceSetupResumeDoesNotDuplicate(t *testing.T) {
	s := newSetupServer(t)
	s.failSquads = true
	err := runSetupForTest(t)
	if err == nil || !strings.Contains(err.Error(), "--resume") {
		t.Fatalf("error = %v, want a hint to resume", err)
	}
	if err := runSetupForTest(t); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error = %v, want refusal without --resume", err)
	}
	s.failSquads = false
	for range 2 {
		if err := runSetupForTest(t, "--resume"); err != nil {
			t.Fatal(err)
		}
		s.assertComplete(t)
	}
}

func TestWorkspaceSetupStopsBeforeCreating(t *testing.T) {
	tests := []struct {
		name string
		edit func(*setupServer)
		args []string
		want string
	}{
		{"offline runtime", func(s *setupServer) { s.runtimeStatus = "offline" }, nil, "multica daemon start"},
		{"unknown exclusion", func(*setupServer) {}, []string{"--exclude-agent", "Nobody"}, "no agent named Nobody"},
		{"nothing to resume", func(*setupServer) {}, []string{"--resume"}, "run without --resume"},
		{"same workspace", func(*setupServer) {}, []string{"--slug", "src", "--resume"}, "must differ"},
		{"hidden squad instructions", func(s *setupServer) {
			source := s.rows["ws-src/squads"][0]
			source["instructions"] = ""
			source["instructions_redacted"] = true
		}, nil, `squad "Delivery": instructions are hidden`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newSetupServer(t)
			tt.edit(s)
			err := runSetupForTest(t, tt.args...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
			if s.writes != 0 {
				t.Errorf("writes = %d, want none", s.writes)
			}
		})
	}
}

func TestWorkspaceSetupReportsFailedCheck(t *testing.T) {
	s := newSetupServer(t)
	s.checkStatus = "blocked"
	if err := runSetupForTest(t); err == nil || !strings.Contains(err.Error(), "NEW-1 ended as blocked") {
		t.Fatalf("error = %v, want the blocked check issue", err)
	}
	s.checkStatus = "todo"
	if err := runSetupForTest(t, "--resume", "--timeout", "300ms"); err == nil || !strings.Contains(err.Error(), "did not finish in time") {
		t.Fatalf("error = %v, want a timeout", err)
	}
}

func TestWorkspaceSetupNeedsTheAgentsAnswer(t *testing.T) {
	for _, tt := range []struct {
		status, author, content string
		ok                      bool
	}{
		{"done", "agent", "READY", true},
		{"in_review", "agent", "**READY**\n", true},
		{"in_review", "agent", "Not READY: no access", false},
		{"done", "member", "READY", false},
	} {
		t.Run(tt.status+" "+tt.author+" "+tt.content, func(t *testing.T) {
			s := newSetupServer(t)
			s.checkStatus = tt.status
			s.checkComment = map[string]any{"author_type": tt.author, "content": tt.content}
			err := runSetupForTest(t, "--timeout", "300ms")
			if tt.ok && err != nil {
				t.Fatalf("error = %v, want success", err)
			}
			if !tt.ok && (err == nil || !strings.Contains(err.Error(), "did not finish in time")) {
				t.Fatalf("error = %v, want a timeout", err)
			}
		})
	}
}
