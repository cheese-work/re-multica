package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestAgentToolUseCountsRuns(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID, ownerID, plainMemberID := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, ownerID)
	agentID := fx.Agent(t, "tool-use-agent", runtimeID, testutil.Cols{"owner_id": ownerID})
	skill := func(name string, fields testutil.Cols) string {
		cols := testutil.Cols{"workspace_id": testWorkspaceID, "name": name, "description": "", "content": ""}
		for key, value := range fields {
			cols[key] = value
		}
		id := fx.Insert(t, "skill", cols)
		fx.Exec(t, `INSERT INTO agent_skill (agent_id, skill_id) VALUES ($1, $2)`, agentID, id)
		fx.Cleanup(t, `DELETE FROM agent_skill WHERE skill_id = $1`, id)
		return id
	}
	changelog, history, unused := skill("Use Change Log", nil), skill("use-history", nil), skill("use-never", nil)
	restricted := skill("use-restricted", testutil.Cols{"visibility": "members", "created_by": plainMemberID})
	run := func(cols testutil.Cols, calls ...[2]string) {
		t.Helper()
		all := testutil.Cols{"runtime_id": runtimeID, "issue_id": fx.Issue(t, "tool use"), "status": "completed", "started_at": testutil.Raw("now()"), "completed_at": testutil.Raw("now()")}
		for k, v := range cols {
			all[k] = v
		}
		task := fx.Task(t, agentID, all)
		for i, call := range calls {
			fx.Exec(t, `INSERT INTO task_message (task_id, seq, type, tool, input) VALUES ($1, $2, 'tool_use', $3, $4::jsonb)`, task, i, call[0], call[1])
		}
	}
	const secret = "tool-use-secret"
	run(nil,
		[2]string{"Skill", `{"skill":"use-restricted"}`},
		[2]string{"Skill", `{"skill":"use-change-log"}`},
		[2]string{"Skill", `{"skill":"use-change-log"}`}, // twice in one run is one run
		[2]string{"mcp__github__get_pr", `{"token":"` + secret + `"}`})
	run(nil,
		[2]string{"exec_command", `{"command":"cat /w/skills/use-change-log-multica/SKILL.md /w/skills/use-history/SKILL.md"}`},
		[2]string{"get_pr", `{"server":"github","arguments":{"n":1}}`},
		[2]string{"deploy", `{"server":"prod-host","region":"x"}`}, // not an MCP call
		[2]string{"odd", `"not an object"`},
		[2]string{"Write", `{"file_path":"/w/skills/use-never/SKILL.md"}`})
	run(nil)
	run(testutil.Cols{"status": "running", "completed_at": nil}, [2]string{"Skill", `{"skill":"use-never"}`})
	run(testutil.Cols{"transcript_purged_at": testutil.Raw("now()")}, [2]string{"Skill", `{"skill":"use-never"}`})
	run(testutil.Cols{"status": "cancelled", "started_at": nil})

	request := func(actorID string) *http.Request {
		return withURLParam(newRequestAs(actorID, http.MethodGet, "/api/agents/"+agentID+"/tool-use", nil), "id", agentID)
	}
	get := func(actorID string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		testHandler.GetAgentToolUse(w, request(actorID))
		return w
	}
	if w := get(plainMemberID); w.Code != http.StatusForbidden {
		t.Fatalf("plain member: got %d, want 403", w.Code)
	}
	w := get(ownerID)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), secret) {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
	var got AgentToolUseResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := AgentToolUseResponse{
		Runs:    3,
		Skills:  []AgentToolUseItem{{changelog, "Use Change Log", 2}, {history, "use-history", 1}, {unused, "use-never", 0}},
		Servers: []AgentToolUseItem{{"", "github", 2}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}

	fx.Exec(t, "UPDATE skill SET visible_to = ARRAY[$2]::uuid[] WHERE id = $1", restricted, ownerID)
	want.Skills = append(want.Skills[:2], AgentToolUseItem{restricted, "use-restricted", 1}, want.Skills[2])
	if w := get(ownerID); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("after skill access grant: got %d %+v, want %+v", w.Code, got, want)
	}

	req := withMemberEvalCtx(t, request(ownerID), ownerID)
	member, _ := ctxMember(req.Context())
	member.Role = "test-no-skill-read"
	req = req.WithContext(middleware.SetMemberContext(req.Context(), testWorkspaceID, member))
	var projected AgentToolUseResponse
	testutil.Call(t, testHandler.GetAgentToolUse, req).Want(http.StatusOK).JSON(&projected)
	want.Skills = []AgentToolUseItem{}
	if !reflect.DeepEqual(projected, want) {
		t.Errorf("without skill read: got %+v, want %+v", projected, want)
	}

	for range agentToolUseRuns {
		run(testutil.Cols{"created_at": testutil.Raw("now() + interval '1 minute'")})
	}
	if err := json.Unmarshal(get(ownerID).Body.Bytes(), &got); err != nil || got.Runs != agentToolUseRuns || got.Skills[0].Runs != 0 {
		t.Fatalf("older runs still count: %v %+v", err, got)
	}
}
