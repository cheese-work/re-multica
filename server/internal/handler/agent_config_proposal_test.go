package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// cleared empties effort and service tier, which needs no catalog evidence.
const cleared = `"thinking_level":"","service_tier":""`

// chatText is the private content of a direct-chat message; no proposal may copy it.
const chatText = "private chat text: please lower the effort"

type proposalFixture struct {
	codexRuntime, codexRuntime2, claudeRuntime string
	targetID, requesterID                      string
	issueID, commentID, taskID                 string
}

// newProposalFixture builds a Codex agent with a model, effort, service tier
// and one credential-bearing argument, plus a running task of another agent
// that a workspace member started with a comment. Each runtime reports a
// model catalog, the only evidence a proposed or kept model is accepted on.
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
	cache := withModelListStores(t)
	levels := func(values ...string) *ModelThinking {
		thinking := &ModelThinking{}
		for _, v := range values {
			thinking.SupportedLevels = append(thinking.SupportedLevels, ThinkingLevel{Value: v, Label: v})
		}
		return thinking
	}
	fast := []ModelServiceTier{{ID: "priority", Name: "Fast"}}
	for runtime, entries := range map[string][]ModelEntry{
		f.codexRuntime: {
			{ID: "gpt-5.5", Label: "gpt-5.5", Thinking: levels("low", "medium", "high"), ServiceTiers: fast, SupportsExplicitStandardServiceTier: true},
			{ID: "gpt-5.4", Label: "gpt-5.4", Thinking: levels("low", "medium")},
		},
		f.codexRuntime2: {{ID: "gpt-5.5", Label: "gpt-5.5"}},
		f.claudeRuntime: {{ID: "claude-sonnet-5-5", Label: "claude-sonnet-5-5", Thinking: levels("high")}},
	} {
		if err := cache.Put(context.Background(), runtime, entries, nil, true); err != nil {
			t.Fatal(err)
		}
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
	f.taskID = f.task(t, "running")
	dbfx.Cleanup(t, `DELETE FROM agent_config_proposal WHERE target_agent_id = $1`, f.targetID)
	return f
}

func (f proposalFixture) task(t *testing.T, status string, over ...testutil.Cols) string {
	t.Helper()
	cols := testutil.Cols{"status": status, "issue_id": f.issueID, "trigger_comment_id": f.commentID,
		"runtime_id": f.codexRuntime, "originator_user_id": testUserID}
	for _, o := range over {
		for k, v := range o {
			cols[k] = v
		}
	}
	cols["accountable_user_id"] = cols["originator_user_id"]
	return dbfx.Task(t, f.requesterID, cols)
}

// chatRun starts a running direct-chat task of the requester in session that
// owns its input batch of two messages, and returns the task and the newest one.
func (f proposalFixture) chatRun(t *testing.T, session string, over ...testutil.Cols) (taskID, messageID string) {
	t.Helper()
	id := uuid.NewString()
	cols := testutil.Cols{"id": id, "issue_id": nil, "trigger_comment_id": nil, "chat_session_id": session, "chat_input_task_id": id}
	for _, o := range over {
		for k, v := range o {
			cols[k] = v
		}
	}
	taskID = f.task(t, "running", cols)
	chatMessage(t, session, taskID, "earlier message of the same turn", `now() - interval '1 minute'`)
	return taskID, chatMessage(t, session, taskID, chatText, `now()`)
}

func chatMessage(t *testing.T, session, taskID, content, at string) string {
	t.Helper()
	return dbfx.Insert(t, "chat_message", testutil.Cols{"chat_session_id": session, "role": "user", "content": content,
		"task_id": taskID, "created_at": testutil.Raw(at)})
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

func (f proposalFixture) propose(t *testing.T, body string, want int) *testutil.Response {
	t.Helper()
	return testutil.Call(t, testHandler.CreateAgentConfigProposal, f.request(body)).Want(want)
}

// settings returns everything a proposal must leave untouched: the target's
// configuration and update stamp, and the number of tasks of both agents.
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

func proposalChanges(t *testing.T, res *testutil.Response) (AgentConfigProposalResponse, map[string]any) {
	t.Helper()
	var got AgentConfigProposalResponse
	var changes map[string]any
	res.JSON(&got)
	if err := json.Unmarshal(got.Changes, &changes); err != nil {
		t.Fatalf("changes %s: %v", got.Changes, err)
	}
	return got, changes
}

// The failover from a Codex agent to Claude must name every carried-over value
// the new runtime cannot take. The accepted proposal changes nothing.
func TestAgentConfigProposal_FailoverRequiresExplicitClears(t *testing.T) {
	f := newProposalFixture(t)
	before := f.settings(t)
	move := `"runtime_id":"` + f.claudeRuntime + `","reason":"Codex quota exhausted"`

	if res := f.propose(t, `{`+move+`,`+cleared+`}`, http.StatusBadRequest); !strings.Contains(res.Text(), "model") {
		t.Fatalf("carried-over Codex model must be refused, got %s", res.Text())
	}
	if res := f.propose(t, `{`+move+`,"model":"claude-sonnet-5-5","thinking_level":"","custom_args":[]}`, http.StatusBadRequest); !strings.Contains(res.Text(), "service_tier") {
		t.Fatalf("a kept service tier must be refused, got %s", res.Text())
	}
	res := f.propose(t, `{`+move+`,"model":"claude-sonnet-5-5",`+cleared+`,"custom_args":[]}`, http.StatusCreated)
	got, changes := proposalChanges(t, res)
	if got.Status != "pending" || got.SourceKind != "comment" || got.SourceID != f.commentID || got.TaskID != f.taskID {
		t.Fatalf("proposal binding = %+v", got)
	}
	want := map[string]any{"runtime_id": f.claudeRuntime, "model": "claude-sonnet-5-5", "thinking_level": "", "service_tier": "", "custom_args": []any{}}
	if !reflect.DeepEqual(changes, want) {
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

// Values the proposal omits are validated as they will stand, not skipped.
func TestAgentConfigProposal_ValidatesKeptValues(t *testing.T) {
	f := newProposalFixture(t)
	// Clearing model and effort keeps the Codex priority tier, which needs a model.
	f.propose(t, `{"model":"","thinking_level":"","reason":"use the runtime default"}`, http.StatusBadRequest)

	_, changes := proposalChanges(t, f.propose(t, `{"runtime_id":"`+f.codexRuntime2+`",`+cleared+`,"reason":"second host"}`, http.StatusCreated))
	if !reflect.DeepEqual(changes, map[string]any{"runtime_id": f.codexRuntime2, "thinking_level": "", "service_tier": ""}) {
		t.Fatalf("changes = %v, want custom_args omitted", changes)
	}
	dbfx.Exec(t, `UPDATE agent SET custom_args = '["--listen", "stdio://"]'::jsonb WHERE id = $1`, f.targetID)
	move := `{"runtime_id":"` + f.codexRuntime2 + `",` + cleared + `,"reason":"move again"}`
	f.propose(t, move, http.StatusCreated)
	dbfx.Cleanup(t, `DELETE FROM agent_runtime_pool_member WHERE agent_id=$1`, f.targetID)
	dbfx.Exec(t, `INSERT INTO agent_runtime_pool_member(agent_id, runtime_id, workspace_id, custom_args)
		VALUES ($1, $2, $3, '["--listen", "stdio://"]')`, f.targetID, f.codexRuntime2, testWorkspaceID)
	f.propose(t, `{"runtime_id":"`+f.codexRuntime2+`",`+cleared+`,"reason":"check saved arguments","request_key":"destination"}`, http.StatusBadRequest)
}

func TestAgentConfigProposal_DeduplicatesByRequestKey(t *testing.T) {
	f := newProposalFixture(t)
	body := `{` + cleared + `,"reason":"drop the fast tier","request_key":"k1"}`
	first, _ := proposalChanges(t, f.propose(t, body, http.StatusCreated))
	second, _ := proposalChanges(t, f.propose(t, body, http.StatusOK))
	if first.ID != second.ID {
		t.Fatalf("repeated request created %s and %s", first.ID, second.ID)
	}
	f.propose(t, `{`+cleared+`,"reason":"something else","request_key":"k1"}`, http.StatusConflict)

	autoBody := `{"model":"gpt-5.4",` + cleared + `,"reason":"cheaper model"}`
	auto1, _ := proposalChanges(t, f.propose(t, autoBody, http.StatusCreated))
	auto2, _ := proposalChanges(t, f.propose(t, autoBody, http.StatusOK))
	if auto1.ID != auto2.ID || auto1.ID == first.ID {
		t.Fatalf("identical input without a key must return one proposal: %s %s", auto1.ID, auto2.ID)
	}
	if n := f.proposals(t); n != 2 {
		t.Fatalf("stored proposals = %d, want 2", n)
	}

	// A retry returns its saved proposal even after the agent gained a tier
	// that the same body would no longer pass validation against.
	dbfx.Exec(t, `UPDATE agent SET thinking_level = NULL, service_tier = NULL WHERE id = $1`, f.targetID)
	modelOnly := `{"model":"gpt-5.4","reason":"cheaper model","request_key":"m1"}`
	saved, _ := proposalChanges(t, f.propose(t, modelOnly, http.StatusCreated))
	dbfx.Exec(t, `UPDATE agent SET service_tier = 'priority' WHERE id = $1`, f.targetID)
	retried, _ := proposalChanges(t, f.propose(t, modelOnly, http.StatusOK))
	if retried.ID != saved.ID {
		t.Fatalf("retry after a settings change returned %s, want %s", retried.ID, saved.ID)
	}
	f.propose(t, `{"model":"gpt-5.5","reason":"cheaper model","request_key":"m1"}`, http.StatusConflict)
}

// The server-only hash keeps the update stamp's full precision, so an edit and
// restore within the same second still reads as a different revision.
func TestAgentConfigProposal_BeforeHashKeepsSubsecondRevision(t *testing.T) {
	f := newProposalFixture(t)
	f.propose(t, `{`+cleared+`,"reason":"r","request_key":"a"}`, http.StatusCreated)
	dbfx.Exec(t, `UPDATE agent SET updated_at = date_trunc('second', updated_at) + interval '1 microsecond' WHERE id = $1`, f.targetID)
	f.propose(t, `{`+cleared+`,"reason":"r","request_key":"b"}`, http.StatusCreated)
	dbfx.Exec(t, `UPDATE agent SET updated_at = updated_at + interval '1 microsecond' WHERE id = $1`, f.targetID)
	f.propose(t, `{`+cleared+`,"reason":"r","request_key":"c"}`, http.StatusCreated)
	if n := dbfx.Count(t, `SELECT count(DISTINCT before_hash) FROM agent_config_proposal WHERE target_agent_id = $1 AND request_key IN ('b', 'c')`, f.targetID); n != 2 {
		t.Fatalf("distinct hashes for two sub-second revisions = %d, want 2", n)
	}
}

func TestAgentConfigProposal_RejectsAmbiguousOrSensitiveInput(t *testing.T) {
	f := newProposalFixture(t)
	googleKey := "AIza" + strings.Repeat("Sy0_-", 7) // synthetic, 35 characters after the prefix
	before := f.settings(t)
	for name, tc := range map[string]struct{ body, want string }{
		"unknown field":          {`{"custom_env":{"A":"b"},"reason":"r"}`, "unknown field"},
		"other casing":           {`{"Model":"gpt-5.4","reason":"r"}`, "unknown field"},
		"null":                   {`{"model":null,` + cleared + `,"reason":"r"}`, "must not be null"},
		"duplicate":              {`{"model":"gpt-5.4","model":"gpt-5.5",` + cleared + `,"reason":"r"}`, "duplicate field"},
		"trailing json":          {`{` + cleared + `,"reason":"r"} {}`, "exactly one JSON object"},
		"nothing to change":      {`{"reason":"r"}`, "at least one"},
		"no reason":              {`{` + cleared + `}`, "reason is required"},
		"null argument":          {`{"custom_args":[null],` + cleared + `,"reason":"r"}`, "only be cleared"},
		"positional argument":    {`{"custom_args":["rm"],` + cleared + `,"reason":"r"}`, "only be cleared"},
		"task token in reason":   {`{` + cleared + `,"reason":"use mat_0123456789abcdef"}`, "credentials"},
		"token in model":         {`{"model":"mat_0123456789abcdef",` + cleared + `,"reason":"r"}`, "credentials"},
		"token in request key":   {`{` + cleared + `,"reason":"r","request_key":"mul_abcdefghijklmnopqrstuvwx"}`, "credentials"},
		"provider key in reason": {`{` + cleared + `,"reason":"use sk-abcdefghijklmnopqrstuv"}`, "credentials"},
		"masked value":           {`{"model":"****",` + cleared + `,"reason":"r"}`, "credentials"},
		"key in backticks":       {`{` + cleared + `,"reason":"use ` + "`sk-abcdefghijklmnopqrstuv`" + ` now"}`, "credentials"},
		"key in brackets":        {`{` + cleared + `,"reason":"rotate (AKIAABCDEFGHIJKLMNOP)."}`, "credentials"},
		"google key, full stop":  {`{` + cleared + `,"reason":"rotate ` + googleKey + `."}`, "credentials"},
		"(google key.)":          {`{` + cleared + `,"reason":"rotate (` + googleKey + `.)"}`, "credentials"},
		"aws key, full stop":     {`{` + cleared + `,"reason":"rotate AKIAQRSTUVWXYZ234567."}`, "credentials"},
		"(aws key.)":             {`{` + cleared + `,"reason":"rotate (AKIAQRSTUVWXYZ234567.)"}`, "credentials"},
		"unlisted model":         {`{"model":"gpt-9",` + cleared + `,"reason":"r"}`, "does not fit"},
		"oversized body":         {`{` + cleared + `,"reason":"r"}` + strings.Repeat(" ", 70000) + `{}`, "64 KiB"},
		"kept effort":            {`{"model":"gpt-5.4","service_tier":"","reason":"r"}`, "thinking_level"},
		"foreign runtime":        {`{"runtime_id":"` + uuid.NewString() + `",` + cleared + `,"reason":"r"}`, "invalid runtime_id"},
		"incompatible model":     {`{"model":"claude-sonnet-5-5",` + cleared + `,"reason":"r"}`, "does not fit"},
		"not an object":          {`["model"]`, "JSON object"},
		"wrong type for a list":  {`{"custom_args":"--search",` + cleared + `,"reason":"r"}`, "invalid request body"},
	} {
		t.Run(name, func(t *testing.T) {
			if res := f.propose(t, tc.body, http.StatusBadRequest); !strings.Contains(res.Text(), tc.want) {
				t.Fatalf("error = %s, want it to mention %q", res.Text(), tc.want)
			}
		})
	}
	if f.proposals(t) != 0 || f.settings(t) != before {
		t.Fatal("a refused proposal was stored or changed settings")
	}
}

func TestAgentConfigProposal_DeniesForgedAndForeignRequests(t *testing.T) {
	f := newProposalFixture(t)
	body := `{` + cleared + `,"reason":"drop the fast tier"}`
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

	for status, run := range map[int]proposalFixture{
		http.StatusForbidden: {targetID: f.targetID, requesterID: f.requesterID, taskID: f.task(t, "completed")},
		http.StatusConflict:  {targetID: f.targetID, requesterID: f.requesterID, taskID: f.task(t, "running", testutil.Cols{"trigger_comment_id": nil})},
	} {
		testutil.Call(t, testHandler.CreateAgentConfigProposal, run.request(body)).Want(status)
	}
	foreignWS := dbfx.Workspace(t, "proposal-foreign-"+suffix, "proposal-foreign-"+suffix)
	foreign := f
	foreign.targetID = dbfx.Agent(t, "proposal-foreign-"+suffix, "", testutil.Cols{"workspace_id": foreignWS})
	testutil.Call(t, testHandler.CreateAgentConfigProposal, foreign.request(body)).Want(http.StatusNotFound)

	stranger := dbfx.User(t, "proposal-stranger-"+suffix, "proposal-stranger-"+suffix+"@multica.ai")
	private := dbfx.Runtime(t, "proposal-private-"+suffix, testutil.Cols{"provider": "codex", "owner_id": stranger})
	f.propose(t, `{"runtime_id":"`+private+`",`+cleared+`,"reason":"r"}`, http.StatusForbidden)
	// A public runtime without an owner cannot run anything.
	ownerlessRuntime := dbfx.Runtime(t, "proposal-ownerless-"+suffix, testutil.Cols{"provider": "codex", "visibility": "public", "owner_id": nil})
	f.propose(t, `{"runtime_id":"`+ownerlessRuntime+`",`+cleared+`,"reason":"r"}`, http.StatusForbidden)

	// A run without an originator acts for nobody, even on an ownerless private agent.
	orphan := f
	orphan.targetID = dbfx.Agent(t, "proposal-orphan-"+suffix, f.codexRuntime, testutil.Cols{"owner_id": nil, "permission_mode": "private"})
	orphan.taskID = f.task(t, "running", testutil.Cols{"originator_user_id": nil})
	dbfx.Cleanup(t, `DELETE FROM agent_config_proposal WHERE target_agent_id = $1`, orphan.targetID)
	testutil.Call(t, testHandler.CreateAgentConfigProposal, orphan.request(body)).Want(http.StatusNotFound)

	if n := f.proposals(t) + dbfx.Count(t, `SELECT count(*) FROM agent_config_proposal WHERE target_agent_id = $1`, orphan.targetID); n != 0 {
		t.Fatalf("denied requests stored %d proposals", n)
	}
}

// Through the real task-token middleware: the run acts for its originator, so
// a private agent that member cannot see is not found, while a visible one is.
func TestAgentConfigProposal_TaskTokenActsForOriginator(t *testing.T) {
	f := newProposalFixture(t)
	suffix := uuid.NewString()[:8]
	viewer := dbfx.User(t, "proposal-viewer-"+suffix, "proposal-viewer-"+suffix+"@multica.ai")
	dbfx.Member(t, testWorkspaceID, viewer, "member")
	stranger := dbfx.User(t, "proposal-owner-"+suffix, "proposal-owner-"+suffix+"@multica.ai")
	hidden := dbfx.Agent(t, "proposal-hidden-"+suffix, f.codexRuntime, testutil.Cols{"owner_id": stranger, "permission_mode": "private"})
	dbfx.Cleanup(t, `DELETE FROM agent_config_proposal WHERE target_agent_id = $1`, hidden)
	taskID := f.task(t, "running", testutil.Cols{"originator_user_id": viewer})
	token := inboxTaskCredential(t, taskID, f.requesterID, testWorkspaceID, testUserID)
	serve := middleware.Auth(testHandler.Queries, nil, nil)(http.HandlerFunc(testHandler.CreateAgentConfigProposal))
	call := func(target string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/agents/"+target+"/config-proposals", strings.NewReader(`{`+cleared+`,"reason":"r"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		serve.ServeHTTP(w, withURLParam(req, "id", target))
		if w.Code != want {
			t.Fatalf("target %s: status %d, want %d: %s", target, w.Code, want, w.Body.String())
		}
	}
	call(hidden, http.StatusNotFound)
	dbfx.Exec(t, `UPDATE agent SET permission_mode = 'public_to' WHERE id = $1`, f.targetID)
	dbfx.Exec(t, `INSERT INTO agent_invocation_target (agent_id, target_type, target_id) VALUES ($1, 'workspace', $2)`, f.targetID, testWorkspaceID)
	dbfx.Cleanup(t, `DELETE FROM agent_invocation_target WHERE agent_id = $1`, f.targetID)
	call(f.targetID, http.StatusCreated)
	if n := dbfx.Count(t, `SELECT count(*) FROM agent_config_proposal WHERE target_agent_id = $1`, hidden); n != 0 {
		t.Fatalf("hidden target got %d proposals", n)
	}
}

// Workspace deletion, comment deletion and run cancellation each hold a row
// the proposal locks before its recheck, so none can end the source between
// the recheck and the insert.
func TestAgentConfigProposal_RechecksRunUnderSourceLocks(t *testing.T) {
	cancelRun := `UPDATE agent_task_queue SET status = 'cancelled' WHERE id = $1`
	// A direct-chat run's source is its session, which chat deletion and the
	// removal of a turn's input both lock first.
	chatSession := func(t *testing.T, f *proposalFixture) string {
		session := dbfx.ChatSession(t, f.requesterID)
		f.taskID, _ = f.chatRun(t, session)
		return session
	}
	for name, tc := range map[string]struct {
		lock   string
		row    func(*testing.T, *proposalFixture) string
		cancel bool
		want   int
	}{
		"workspace deletion": {`SELECT id FROM workspace WHERE id = $1 FOR UPDATE`, func(*testing.T, *proposalFixture) string { return testWorkspaceID }, true, http.StatusForbidden},
		"comment deletion":   {`UPDATE comment SET deleted_at = now() WHERE id = $1`, func(_ *testing.T, f *proposalFixture) string { return f.commentID }, false, http.StatusConflict},
		"run cancellation":   {cancelRun, func(_ *testing.T, f *proposalFixture) string { return f.taskID }, false, http.StatusForbidden},
		"chat deletion":      {`DELETE FROM chat_session WHERE id = $1`, chatSession, false, http.StatusConflict},
		"chat input removal": {`WITH s AS (SELECT id FROM chat_session WHERE id = $1 FOR UPDATE) DELETE FROM chat_message WHERE chat_session_id IN (SELECT id FROM s)`, chatSession, false, http.StatusConflict},
		"bound message moved": {`WITH s AS (SELECT id FROM chat_session WHERE id = $1 FOR UPDATE) UPDATE chat_message SET task_id = gen_random_uuid()
			WHERE id = (SELECT id FROM chat_message WHERE chat_session_id IN (SELECT id FROM s) ORDER BY created_at DESC LIMIT 1)`, chatSession, false, http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			f := newProposalFixture(t)
			row := tc.row(t, &f)
			ctx := context.Background()
			tx, err := testPool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, tc.lock, row); err != nil {
				t.Fatal(err)
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				testHandler.CreateAgentConfigProposal(w, f.request(`{`+cleared+`,"reason":"r"}`))
				done <- w
			}()
			select {
			case w := <-done:
				t.Fatalf("proposal finished while %s held its row: %d %s", name, w.Code, w.Body.String())
			case <-time.After(300 * time.Millisecond):
			}
			if tc.cancel {
				if _, err := tx.Exec(ctx, cancelRun, f.taskID); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if w := <-done; w.Code != tc.want {
				t.Fatalf("status after %s = %d, want %d: %s", name, w.Code, tc.want, w.Body.String())
			}
			if n := f.proposals(t); n != 0 {
				t.Fatalf("stored %d proposals after %s", n, name)
			}
		})
	}
}

// Effort and service tier must be listed for the resulting model in the
// runtime's reported catalog, kept values included. Clearing needs no evidence.
func TestAgentConfigProposal_ChecksEffortAndTierAgainstCatalog(t *testing.T) {
	f := newProposalFixture(t)
	suffix := uuid.NewString()[:8]
	uncataloged := dbfx.Runtime(t, "proposal-uncataloged-"+suffix, testutil.Cols{"provider": "codex", "visibility": "public"})
	before := f.settings(t)
	for name, tc := range map[string]struct{ body, want string }{
		"unlisted effort":                 {`{"thinking_level":"xhigh","reason":"r"}`, "thinking_level"},
		"kept effort the new model lacks": {`{"model":"gpt-5.4","reason":"r"}`, "thinking_level"},
		"kept tier the new model lacks":   {`{"model":"gpt-5.4","thinking_level":"medium","reason":"r"}`, "service_tier"},
		"unlisted tier":                   {`{"service_tier":"flex","reason":"r"}`, "service_tier"},
		"effort without a model":          {`{"model":"","service_tier":"","reason":"r"}`, "thinking_level"},
		"model without an effort catalog": {`{"runtime_id":"` + f.codexRuntime2 + `","service_tier":"","reason":"r"}`, "thinking_level"},
		"runtime without a catalog":       {`{"runtime_id":"` + uncataloged + `","model":"","thinking_level":"","service_tier":"priority","reason":"r"}`, "service_tier"},
		"standard tier without CLI flag":  {`{"runtime_id":"` + f.codexRuntime2 + `","thinking_level":"","service_tier":"default","reason":"r"}`, "service_tier"},
	} {
		t.Run(name, func(t *testing.T) {
			if res := f.propose(t, tc.body, http.StatusBadRequest); !strings.Contains(res.Text(), tc.want) {
				t.Fatalf("error = %s, want it to mention %q", res.Text(), tc.want)
			}
		})
	}
	if n := f.proposals(t); n != 0 {
		t.Fatalf("refused proposals stored %d rows", n)
	}

	_, changes := proposalChanges(t, f.propose(t, `{"thinking_level":"medium","reason":"lower effort"}`, http.StatusCreated))
	if !reflect.DeepEqual(changes, map[string]any{"thinking_level": "medium"}) {
		t.Fatalf("changes = %v, want only the effort", changes)
	}
	f.propose(t, `{"model":"gpt-5.4","thinking_level":"low","service_tier":"","reason":"cheaper model"}`, http.StatusCreated)
	f.propose(t, `{"runtime_id":"`+uncataloged+`","model":"",`+cleared+`,"reason":"no catalog yet"}`, http.StatusCreated)
	// Codex standard routing is a CLI capability the catalog flags, not a listed tier.
	f.propose(t, `{"service_tier":"default","reason":"standard routing"}`, http.StatusCreated)
	if after := f.settings(t); after != before {
		t.Fatalf("proposal changed settings or runs:\nbefore %s\nafter  %s", before, after)
	}
	dbfx.Exec(t, `UPDATE agent SET service_tier = 'default' WHERE id = $1`, f.targetID)
	f.propose(t, `{"thinking_level":"low","reason":"keep standard routing"}`, http.StatusCreated)
	f.propose(t, `{"runtime_id":"`+f.codexRuntime2+`","thinking_level":"","reason":"keep standard routing"}`, http.StatusBadRequest)
}

// A direct-chat run binds its proposal to the newest message of its own input,
// by ID only, and is validated like an issue run.
func TestAgentConfigProposal_BindsDirectChatToItsOwnMessage(t *testing.T) {
	f := newProposalFixture(t)
	dm := f
	var messageID string
	dm.taskID, messageID = f.chatRun(t, dbfx.ChatSession(t, f.requesterID))
	before := f.settings(t)
	body := `{"thinking_level":"medium","reason":"lower effort","request_key":"dm"}`

	res := dm.propose(t, body, http.StatusCreated)
	got, changes := proposalChanges(t, res)
	if got.Status != "pending" || got.SourceKind != "chat_message" || got.SourceID != messageID || got.TaskID != dm.taskID {
		t.Fatalf("proposal binding = %+v, want chat_message %s", got, messageID)
	}
	if !reflect.DeepEqual(changes, map[string]any{"thinking_level": "medium"}) {
		t.Fatalf("changes = %v", changes)
	}
	if strings.Contains(res.Text(), chatText) {
		t.Fatalf("response copies the chat message: %s", res.Text())
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM agent_config_proposal WHERE id = $1 AND source_kind = 'chat_message' AND source_id = $2
		AND strpos(changes::text || reason || request_key, $3) = 0`, got.ID, messageID, chatText); n != 1 {
		t.Fatalf("stored chat proposals without a copy of the message = %d, want 1", n)
	}

	retried, _ := proposalChanges(t, dm.propose(t, body, http.StatusOK))
	if retried.ID != got.ID {
		t.Fatalf("retry created %s, want %s", retried.ID, got.ID)
	}
	dm.propose(t, `{"thinking_level":"low","reason":"lower effort","request_key":"dm"}`, http.StatusConflict)
	dm.propose(t, `{"thinking_level":"xhigh","reason":"r"}`, http.StatusBadRequest)
	dm.propose(t, `{`+cleared+`,"reason":"rotate sk-abcdefghijklmnopqrstuv"}`, http.StatusBadRequest)
	if n := f.proposals(t); n != 1 {
		t.Fatalf("stored proposals = %d, want 1", n)
	}
	if after := f.settings(t); after != before {
		t.Fatalf("proposal changed settings or runs:\nbefore %s\nafter  %s", before, after)
	}
}

// A chat run binds only to its own direct chat with the requester, started by
// the run's originator, and only to a member's message still in its input.
func TestAgentConfigProposal_DeniesForeignOrMissingChatSources(t *testing.T) {
	f := newProposalFixture(t)
	suffix := uuid.NewString()[:8]
	stranger := dbfx.User(t, "proposal-dm-stranger-"+suffix, "proposal-dm-stranger-"+suffix+"@multica.ai")
	foreignWS := dbfx.Workspace(t, "proposal-dm-foreign-"+suffix, "proposal-dm-foreign-"+suffix)
	own := func(t *testing.T) (string, string) { return f.chatRun(t, dbfx.ChatSession(t, f.requesterID)) }
	for name, run := range map[string]func(*testing.T) string{
		"another agent's chat": func(t *testing.T) string {
			id, _ := f.chatRun(t, dbfx.ChatSession(t, f.targetID))
			return id
		},
		"another member's chat": func(t *testing.T) string {
			id, _ := f.chatRun(t, dbfx.ChatSession(t, f.requesterID, testutil.Cols{"creator_id": stranger}))
			return id
		},
		"foreign workspace chat": func(t *testing.T) string {
			id, _ := f.chatRun(t, dbfx.ChatSession(t, f.requesterID, testutil.Cols{"workspace_id": foreignWS}))
			return id
		},
		"channel or legacy turn": func(t *testing.T) string {
			id, _ := f.chatRun(t, dbfx.ChatSession(t, f.requesterID), testutil.Cols{"chat_input_task_id": nil})
			return id
		},
		"removed input": func(t *testing.T) string {
			id, _ := own(t)
			dbfx.Exec(t, `DELETE FROM chat_message WHERE task_id = $1`, id)
			return id
		},
		"newest message from another chat": func(t *testing.T) string {
			id, _ := own(t)
			chatMessage(t, dbfx.ChatSession(t, f.requesterID), id, "forged", `now() + interval '1 minute'`)
			return id
		},
		"wakeup turn": func(t *testing.T) string {
			id, message := own(t)
			dbfx.Exec(t, `UPDATE chat_message SET wakeup_id = gen_random_uuid() WHERE id = $1`, message)
			return id
		},
		"earlier wakeup message": func(t *testing.T) string {
			id, message := own(t)
			dbfx.Exec(t, `UPDATE chat_message SET wakeup_id = gen_random_uuid() WHERE task_id = $1 AND id <> $2`, id, message)
			return id
		},
		"earlier channel message": func(t *testing.T) string {
			id, message := own(t)
			dbfx.Exec(t, `UPDATE chat_message SET channel_ingested = true WHERE task_id = $1 AND id <> $2`, id, message)
			return id
		},
		"sealed channel turn": func(t *testing.T) string {
			id, _ := own(t)
			dbfx.Exec(t, `UPDATE chat_message SET channel_ingested = true WHERE task_id = $1`, id)
			return id
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := f
			r.taskID = run(t)
			r.propose(t, `{`+cleared+`,"reason":"drop the fast tier"}`, http.StatusConflict)
		})
	}
	if n := f.proposals(t); n != 0 {
		t.Fatalf("denied chat sources stored %d proposals", n)
	}
	// A member's own message in a session that is also linked to a channel still binds.
	linked := dbfx.ChatSession(t, f.requesterID)
	dbfx.Insert(t, "channel_chat_session_binding", testutil.Cols{"chat_session_id": linked, "installation_id": uuid.NewString(),
		"channel_type": "slack", "channel_chat_id": "proposal-" + suffix, "chat_type": "p2p"})
	control := f
	var message string
	control.taskID, message = f.chatRun(t, linked)
	if got, _ := proposalChanges(t, control.propose(t, `{`+cleared+`,"reason":"drop the fast tier"}`, http.StatusCreated)); got.SourceID != message {
		t.Fatalf("channel-linked DM bound to %s, want %s", got.SourceID, message)
	}
}

// Undelivered guidance can still move to another turn, so a chat proposal binds
// only to delivered input and rechecks that binding under the session lock and
// on retry.
func TestAgentConfigProposal_BindsOnlyDeliveredChatInput(t *testing.T) {
	f := newProposalFixture(t)
	session := dbfx.ChatSession(t, f.requesterID)
	dm := f
	var input string
	dm.taskID, input = f.chatRun(t, session)
	guidance := func(status, at string) string {
		id := chatMessage(t, session, dm.taskID, "guidance "+status, at)
		dbfx.InsertNoID(t, "chat_task_supplement", testutil.Cols{"task_id": dm.taskID, "message_id": id, "chat_session_id": session,
			"workspace_id": testWorkspaceID, "author_id": testUserID, "status": status}, "message_id = $1", id)
		return id
	}
	guidance("pending", `now() + interval '1 minute'`)
	body := `{"thinking_level":"medium","reason":"lower effort","request_key":"g"}`

	// The failed steer moves to a new turn while the proposal waits for the session.
	ctx := context.Background()
	tx, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `WITH s AS (SELECT id FROM chat_session WHERE id = $1 FOR UPDATE),
		moved AS (UPDATE chat_task_supplement SET status = 'requeued' WHERE chat_session_id IN (SELECT id FROM s) AND status = 'pending' RETURNING message_id)
		UPDATE chat_message SET task_id = gen_random_uuid() WHERE id IN (SELECT message_id FROM moved)`, session); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		testHandler.CreateAgentConfigProposal(w, dm.request(body))
		done <- w
	}()
	select {
	case w := <-done:
		t.Fatalf("proposal finished while the session was held: %d %s", w.Code, w.Body.String())
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	w := <-done
	var saved AgentConfigProposalResponse
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil || w.Code != http.StatusCreated || saved.SourceID != input {
		t.Fatalf("proposal after the steer moved = %d %s, want 201 bound to %s", w.Code, w.Body.String(), input)
	}

	// A retry returns the saved proposal while its message stays in the run's
	// input, even after newer guidance is delivered, which a new proposal binds to.
	for range 2 {
		if got, _ := proposalChanges(t, dm.propose(t, body, http.StatusOK)); got.ID != saved.ID {
			t.Fatalf("retry returned %s, want %s", got.ID, saved.ID)
		}
		guidance("delivered", `now() + interval '2 minutes'`)
	}
	if got, _ := proposalChanges(t, dm.propose(t, `{"thinking_level":"low","reason":"lower still"}`, http.StatusCreated)); got.SourceID == input {
		t.Fatalf("a new proposal ignored delivered guidance and bound to %s", got.SourceID)
	}
	// Once the bound message leaves the run's input, the retry no longer belongs to this run.
	dbfx.Exec(t, `UPDATE chat_message SET task_id = gen_random_uuid() WHERE id = $1`, input)
	dm.propose(t, body, http.StatusConflict)
	if n := f.proposals(t); n != 2 {
		t.Fatalf("stored proposals = %d, want 2", n)
	}
}
