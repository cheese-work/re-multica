package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/testutil"
)

type proposalFixture struct {
	codexRuntime, codexRuntime2, claudeRuntime string
	targetID, requesterID                      string
	issueID, commentID, taskID                 string
}

// newProposalFixture builds a Codex agent with a model, effort, service tier
// and one credential-bearing argument, plus a running task of another agent
// that was started by a comment.
func newProposalFixture(t *testing.T) proposalFixture {
	t.Helper()
	if testHandler == nil {
		t.Skip("database not available")
	}
	suffix := uuid.NewString()[:8]
	f := proposalFixture{
		codexRuntime:  dbfx.Runtime(t, "proposal-codex-"+suffix, testutil.Cols{"provider": "codex", "visibility": "public"}),
		codexRuntime2: dbfx.Runtime(t, "proposal-codex2-"+suffix, testutil.Cols{"provider": "codex", "visibility": "public"}),
		claudeRuntime: dbfx.Runtime(t, "proposal-claude-"+suffix, testutil.Cols{"provider": "claude", "visibility": "public"}),
	}
	f.targetID = dbfx.Agent(t, "proposal-target-"+suffix, f.codexRuntime, testutil.Cols{
		"model":          "gpt-5.5",
		"thinking_level": "high",
		"service_tier":   "priority",
		"custom_args":    testutil.Raw(`'["--search", "--token=abcdefgh12345"]'::jsonb`),
	})
	f.requesterID = dbfx.Agent(t, "proposal-requester-"+suffix, f.codexRuntime)
	f.issueID = dbfx.Issue(t, "proposal source "+suffix)
	f.commentID = dbfx.Comment(t, f.issueID, "please fail over")
	f.taskID = dbfx.Task(t, f.requesterID, testutil.Cols{
		"status": "running", "issue_id": f.issueID, "trigger_comment_id": f.commentID, "runtime_id": f.codexRuntime,
	})
	dbfx.Cleanup(t, `DELETE FROM agent_config_proposal WHERE target_agent_id = $1`, f.targetID)
	return f
}

func (f proposalFixture) request(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/agents/"+f.targetID+"/config-proposals", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-ID", testUserID)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("X-Actor-Source", "task_token")
	req.Header.Set("X-Agent-ID", f.requesterID)
	req.Header.Set("X-Task-ID", f.taskID)
	return withURLParam(req, "id", f.targetID)
}

// settings returns everything a proposal must leave untouched: the target's
// configuration and update stamp, and the number of queued or running tasks.
func (f proposalFixture) settings(t *testing.T) string {
	t.Helper()
	var s string
	dbfx.QueryRow(t, `SELECT concat_ws('|', runtime_id, model, thinking_level, service_tier, custom_args::text, updated_at,
		(SELECT count(*) FROM agent_task_queue WHERE agent_id IN ($1, $2)))
		FROM agent WHERE id = $1`, f.targetID, f.requesterID).Scan(&s)
	return s
}

func (f proposalFixture) proposals(t *testing.T) int {
	t.Helper()
	return dbfx.Count(t, `SELECT count(*) FROM agent_config_proposal WHERE target_agent_id = $1`, f.targetID)
}

// The failover from a Codex agent to Claude must name every carried-over value
// the new runtime cannot take. The accepted proposal changes nothing.
func TestAgentConfigProposal_FailoverRequiresExplicitClears(t *testing.T) {
	f := newProposalFixture(t)
	before := f.settings(t)

	res := testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(`{"runtime_id":"`+f.claudeRuntime+`","reason":"Codex quota exhausted"}`)).Want(http.StatusBadRequest)
	if !strings.Contains(res.Text(), "model") {
		t.Fatalf("carried-over Codex model must be refused, got %s", res.Text())
	}
	res = testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(`{"runtime_id":"`+f.claudeRuntime+`","model":"claude-sonnet-5-5","thinking_level":"","custom_args":[],"reason":"Codex quota exhausted"}`)).Want(http.StatusBadRequest)
	if !strings.Contains(res.Text(), "service_tier") {
		t.Fatalf("omitted service tier must be refused on Claude, got %s", res.Text())
	}

	var got AgentConfigProposalResponse
	res = testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(`{"runtime_id":"`+f.claudeRuntime+`","model":"claude-sonnet-5-5","thinking_level":"","service_tier":"","custom_args":[],"reason":"Codex quota exhausted"}`)).Want(http.StatusCreated)
	res.JSON(&got)
	if got.Status != "pending" || got.SourceKind != "comment" || got.SourceID != f.commentID || got.TaskID != f.taskID {
		t.Fatalf("proposal binding = %+v", got)
	}
	want := map[string]any{"runtime_id": f.claudeRuntime, "model": "claude-sonnet-5-5", "thinking_level": "", "service_tier": "", "custom_args": []any{}}
	if changes := proposalChanges(t, got); !reflect.DeepEqual(changes, want) {
		t.Fatalf("changes = %v, want %v", changes, want)
	}
	if body := res.Text(); strings.Contains(body, "abcdefgh12345") || strings.Contains(body, "before_hash") || strings.Contains(body, "gpt-5.5") {
		t.Fatalf("response echoes current settings or the server hash: %s", body)
	}
	if after := f.settings(t); after != before {
		t.Fatalf("proposal changed settings or runs:\nbefore %s\nafter  %s", before, after)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM agent_config_proposal WHERE id = $1 AND requester_agent_id = $2 AND length(before_hash) = 64`, got.ID, f.requesterID); n != 1 {
		t.Fatalf("stored proposals = %d, want 1", n)
	}
}

func proposalChanges(t *testing.T, got AgentConfigProposalResponse) map[string]any {
	t.Helper()
	var changes map[string]any
	if err := json.Unmarshal(got.Changes, &changes); err != nil {
		t.Fatalf("changes %s: %v", got.Changes, err)
	}
	return changes
}

// Omitting custom_args on a runtime move keeps them, unlike [] above, and the
// kept arguments are validated against the new runtime.
func TestAgentConfigProposal_OmittedFieldsAreKept(t *testing.T) {
	f := newProposalFixture(t)
	var got AgentConfigProposalResponse
	testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(`{"runtime_id":"`+f.codexRuntime2+`","reason":"move to the second host"}`)).Want(http.StatusCreated).JSON(&got)
	if changes := proposalChanges(t, got); !reflect.DeepEqual(changes, map[string]any{"runtime_id": f.codexRuntime2}) {
		t.Fatalf("changes = %v, want only runtime_id", changes)
	}
	dbfx.Exec(t, `UPDATE agent SET custom_args = '["--listen", "stdio://"]'::jsonb WHERE id = $1`, f.targetID)
	testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(`{"runtime_id":"`+f.codexRuntime2+`","reason":"move again"}`)).Want(http.StatusBadRequest)
}

func TestAgentConfigProposal_DeduplicatesByRequestKey(t *testing.T) {
	f := newProposalFixture(t)
	body := `{"service_tier":"","reason":"drop the fast tier","request_key":"k1"}`
	var first, second, auto1, auto2 AgentConfigProposalResponse
	testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(body)).Want(http.StatusCreated).JSON(&first)
	testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(body)).Want(http.StatusOK).JSON(&second)
	if first.ID != second.ID {
		t.Fatalf("repeated request created %s and %s", first.ID, second.ID)
	}
	testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(`{"service_tier":"","reason":"something else","request_key":"k1"}`)).Want(http.StatusConflict)

	autoBody := `{"model":"gpt-5.4","reason":"cheaper model"}`
	testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(autoBody)).Want(http.StatusCreated).JSON(&auto1)
	testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(autoBody)).Want(http.StatusOK).JSON(&auto2)
	if auto1.ID != auto2.ID || auto1.ID == first.ID {
		t.Fatalf("identical input without a key must return one proposal: %s %s", auto1.ID, auto2.ID)
	}
	if n := f.proposals(t); n != 2 {
		t.Fatalf("stored proposals = %d, want 2", n)
	}
}

func TestAgentConfigProposal_RejectsAmbiguousOrSensitiveInput(t *testing.T) {
	f := newProposalFixture(t)
	before := f.settings(t)
	for name, body := range map[string]string{
		"unknown field":         `{"custom_env":{"A":"b"},"reason":"r"}`,
		"other casing":          `{"Model":"gpt-5.4","reason":"r"}`,
		"null":                  `{"model":null,"reason":"r"}`,
		"duplicate":             `{"model":"gpt-5.4","model":"gpt-5.5","reason":"r"}`,
		"nothing to change":     `{"reason":"r"}`,
		"no reason":             `{"model":"gpt-5.4"}`,
		"credential in args":    `{"custom_args":["--api-key=sk-abcdefghijklmnopqrstuv"],"reason":"r"}`,
		"masked args":           `{"custom_args":["--token=****"],"reason":"r"}`,
		"credential in reason":  `{"model":"gpt-5.4","reason":"use sk-abcdefghijklmnopqrstuv"}`,
		"blocked runtime flag":  `{"custom_args":["--listen","stdio://"],"reason":"r"}`,
		"unknown service tier":  `{"runtime_id":"` + f.claudeRuntime + `","model":"claude-sonnet-5-5","custom_args":[],"service_tier":"priority","reason":"r"}`,
		"foreign runtime":       `{"runtime_id":"` + uuid.NewString() + `","reason":"r"}`,
		"incompatible model":    `{"model":"claude-sonnet-5-5","reason":"r"}`,
		"not an object":         `["model"]`,
		"wrong type for a list": `{"custom_args":"--search","reason":"r"}`,
	} {
		t.Run(name, func(t *testing.T) {
			testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(body)).Want(http.StatusBadRequest)
		})
	}
	if f.proposals(t) != 0 || f.settings(t) != before {
		t.Fatal("a refused proposal was stored or changed settings")
	}
}

func TestAgentConfigProposal_DeniesForgedAndForeignRequests(t *testing.T) {
	f := newProposalFixture(t)
	body := `{"service_tier":"","reason":"drop the fast tier"}`
	suffix := uuid.NewString()[:8]

	member := f.request(body)
	member.Header.Del("X-Actor-Source")
	testutil.Call(t, testHandler.CreateAgentConfigProposal, member).Want(http.StatusForbidden)

	publicMCP := f.request(body)
	publicMCP.Header.Set("X-Actor-Source", "mcp")
	testutil.Call(t, testHandler.CreateAgentConfigProposal, publicMCP).Want(http.StatusForbidden)

	otherAgent := f.request(body)
	otherAgent.Header.Set("X-Agent-ID", f.targetID)
	testutil.Call(t, testHandler.CreateAgentConfigProposal, otherAgent).Want(http.StatusForbidden)

	done := f
	done.taskID = dbfx.Task(t, f.requesterID, testutil.Cols{"status": "completed", "issue_id": f.issueID, "trigger_comment_id": f.commentID, "runtime_id": f.codexRuntime})
	testutil.Call(t, testHandler.CreateAgentConfigProposal, done.request(body)).Want(http.StatusForbidden)

	noSource := f
	noSource.taskID = dbfx.Task(t, f.requesterID, testutil.Cols{"status": "running", "issue_id": f.issueID, "runtime_id": f.codexRuntime})
	testutil.Call(t, testHandler.CreateAgentConfigProposal, noSource.request(body)).Want(http.StatusConflict)

	foreignWS := dbfx.Workspace(t, "proposal-foreign-"+suffix, "proposal-foreign-"+suffix)
	foreign := f
	foreign.targetID = dbfx.Agent(t, "proposal-foreign-"+suffix, "", testutil.Cols{"workspace_id": foreignWS})
	testutil.Call(t, testHandler.CreateAgentConfigProposal, foreign.request(body)).Want(http.StatusNotFound)

	stranger := dbfx.User(t, "proposal-stranger-"+suffix, "proposal-stranger-"+suffix+"@multica.ai")
	private := dbfx.Runtime(t, "proposal-private-"+suffix, testutil.Cols{"provider": "codex", "owner_id": stranger})
	testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(`{"runtime_id":"`+private+`","reason":"r"}`)).Want(http.StatusForbidden)

	if n := f.proposals(t); n != 0 {
		t.Fatalf("denied requests stored %d proposals", n)
	}
}

func TestAgentConfigProposal_BindsChatSource(t *testing.T) {
	f := newProposalFixture(t)
	session := dbfx.ChatSession(t, f.requesterID)
	chat := f
	chat.taskID = dbfx.Task(t, f.requesterID, testutil.Cols{"status": "running", "chat_session_id": session, "runtime_id": f.codexRuntime})
	message := dbfx.Insert(t, "chat_message", testutil.Cols{"chat_session_id": session, "role": "user", "content": "fail over please", "task_id": chat.taskID})

	var got AgentConfigProposalResponse
	testutil.Call(t, testHandler.CreateAgentConfigProposal, chat.request(`{"service_tier":"","reason":"drop the fast tier"}`)).Want(http.StatusCreated).JSON(&got)
	if got.SourceKind != "chat_message" || got.SourceID != message {
		t.Fatalf("source = %s %s, want chat_message %s", got.SourceKind, got.SourceID, message)
	}
}
