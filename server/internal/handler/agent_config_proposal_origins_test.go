package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/agentquestion"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/daemon"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// proposalOrigins drives both agent-facing origins end to end: the built
// `multica` binary running `agent propose-update`, and the daemon's task-local
// MCP server answering propose_agent_update. Both reach the real handler
// through the real auth middleware with a task token stored for the run, so
// the run's identity comes from the token, never from the client.
type proposalOrigins struct {
	f             proposalFixture
	bin, api, mcp string
	token         string
	env           []string // overrides for the CLI's environment
}

// proposalCLI is the `multica` binary, built once per test process with the
// same race setting as this test so the build cache is shared.
var proposalCLI = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "proposal-cli-")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "multica")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	args := []string{"build", "-o", bin}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "-race" && s.Value == "true" {
				args = append(args, "-race")
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "go", append(args, "../../cmd/multica")...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("build multica: %v\n%s", err, out)
	}
	return bin, nil
})

func buildProposalCLI(t *testing.T) string {
	t.Helper()
	bin, err := proposalCLI()
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

func newProposalOrigins(t *testing.T, f proposalFixture, bin string) proposalOrigins {
	t.Helper()
	token, err := auth.GenerateAgentTaskToken()
	if err != nil {
		t.Fatal(err)
	}
	dbfx.Insert(t, "task_token", testutil.Cols{"token_hash": auth.HashToken(token), "task_id": f.taskID, "agent_id": f.requesterID,
		"workspace_id": testWorkspaceID, "user_id": testUserID, "expires_at": testutil.Raw(`now() + interval '1 hour'`)})
	dbfx.Cleanup(t, `DELETE FROM task_token WHERE task_id = $1`, f.taskID)

	router := chi.NewRouter()
	router.With(middleware.Auth(testHandler.Queries, nil, nil)).Post("/api/agents/{id}/config-proposals", testHandler.CreateAgentConfigProposal)
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	config, set, err := daemon.StartTaskAgentProposalMCP(ctx, daemon.Task{ID: f.taskID, AgentID: f.requesterID, WorkspaceID: testWorkspaceID, AuthToken: token}, srv.URL, nil)
	if err != nil {
		t.Fatalf("start propose_agent_update: %v", err)
	}
	t.Cleanup(set.Close)
	var doc struct {
		MCPServers map[string]struct{ URL string } `json:"mcpServers"`
	}
	if err := json.Unmarshal(config, &doc); err != nil {
		t.Fatal(err)
	}
	return proposalOrigins{f: f, bin: bin, api: srv.URL, mcp: doc.MCPServers["multica-task"].URL, token: token}
}

// viaCLI runs `multica agent propose-update` as an agent run would, and returns
// the proposal or the HTTP status of the refusal.
func (o proposalOrigins) viaCLI(t *testing.T, flags ...string) (AgentConfigProposalResponse, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	home := t.TempDir()
	cmd := exec.CommandContext(ctx, o.bin, append([]string{"agent", "propose-update", o.f.targetID, "--output", "json"}, flags...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home, "MULTICA_DEBUG=1",
		"MULTICA_SERVER_URL=" + o.api, "MULTICA_TOKEN=" + o.token, "MULTICA_WORKSPACE_ID=" + testWorkspaceID,
		"MULTICA_AGENT_ID=" + o.f.requesterID, "MULTICA_TASK_ID=" + o.f.taskID}
	cmd.Env = append(cmd.Env, o.env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if out := stderr.String(); strings.Contains(out, "status=") && len(out) >= strings.Index(out, "status=")+10 {
			i := strings.Index(out, "status=")
			return AgentConfigProposalResponse{}, out[i : i+10]
		}
		t.Fatalf("multica: %v\n%s", err, stderr.String())
	}
	var got AgentConfigProposalResponse
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", stdout.String(), err)
	}
	return got, ""
}

// viaMCP calls propose_agent_update on the task-local MCP server.
func (o proposalOrigins) viaMCP(t *testing.T, args string) (AgentConfigProposalResponse, string) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"propose_agent_update","arguments":{"agent_id":"` + o.f.targetID + `",` + args + `}}}`
	resp, err := http.Post(o.mcp, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var rpc struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rpc); err != nil || len(rpc.Result.Content) != 1 {
		t.Fatalf("tool response: %+v %v", rpc, err)
	}
	text := rpc.Result.Content[0].Text
	if strings.Contains(text, o.token) {
		t.Fatalf("tool result exposes the task token: %s", text)
	}
	if rpc.Result.IsError {
		if i := strings.Index(text, "returned "); i >= 0 {
			return AgentConfigProposalResponse{}, "status=" + text[i+9:i+12]
		}
		t.Fatalf("tool error: %s", text)
	}
	var got AgentConfigProposalResponse
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
	return got, ""
}

// snapshot is everything a proposal must leave alone, row by row: the target's
// settings, every task of both agents, every comment on the issue including
// native question payloads and answers, and every message in the requester's chats.
func (f proposalFixture) snapshot(t *testing.T) string {
	t.Helper()
	var s string
	dbfx.QueryRow(t, `SELECT concat_ws(E'\n',
		(SELECT row_to_json(a)::text FROM agent a WHERE a.id = $2),
		(SELECT string_agg(row_to_json(q)::text, E'\n' ORDER BY q.id) FROM agent_task_queue q WHERE q.agent_id IN ($2, $3)),
		(SELECT string_agg(row_to_json(c)::text, E'\n' ORDER BY c.id) FROM comment c WHERE c.issue_id = $1),
		(SELECT string_agg(row_to_json(m)::text, E'\n' ORDER BY m.id) FROM chat_message m JOIN chat_session s ON s.id = m.chat_session_id WHERE s.agent_id = $3))`,
		f.issueID, f.targetID, f.requesterID).Scan(&s)
	return s
}

// seedNativeQuestion stores an answered native question card on the issue in
// the shape the question and answer handlers write, so the snapshot covers a
// valid card's payload, answer and answer fields.
func (f proposalFixture) seedNativeQuestion(t *testing.T) (questionID, answerID string) {
	t.Helper()
	payload, err := agentquestion.Normalize(agentquestion.Payload{Questions: []agentquestion.Question{{
		ID: "runtime", Type: agentquestion.TypeSingle, Title: "Which runtime should take over?",
		Options: []agentquestion.Option{{ID: "codex", Label: "Codex"}, {ID: "claude", Label: "Claude"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	answers, err := agentquestion.NormalizeAnswers(payload, []agentquestion.Answer{{QuestionID: "runtime", OptionIDs: []string{"claude"}}})
	if err != nil {
		t.Fatal(err)
	}
	questionID = dbfx.Comment(t, f.issueID, "Which runtime should take over?", testutil.Cols{"author_type": "agent", "author_id": f.requesterID, "question": payload})
	answerID = dbfx.Comment(t, f.issueID, "Claude", testutil.Cols{"parent_id": questionID,
		"question_answer": agentquestion.AnswerPayload{QuestionCommentID: questionID, Answers: answers}})
	dbfx.Exec(t, `UPDATE comment SET question_answered_at = now(), question_answer_comment_id = $2 WHERE id = $1`, questionID, answerID)
	return questionID, answerID
}

// requireValidAnsweredQuestion reads the card back and checks it by the rules
// the question handlers apply: the payload decodes strictly and normalizes to
// itself, the answer names this question and answers it validly, the question
// records that answer, and the proposing run is still running.
func (f proposalFixture) requireValidAnsweredQuestion(t *testing.T, questionID, answerID string) {
	t.Helper()
	var rawQuestion, rawAnswer []byte
	var linked, parent, runStatus string
	var answered bool
	dbfx.QueryRow(t, `SELECT q.question, a.question_answer, coalesce(q.question_answer_comment_id::text, ''),
		coalesce(a.parent_id::text, ''), q.question_answered_at IS NOT NULL, (SELECT status FROM agent_task_queue WHERE id = $3)
		FROM comment q, comment a WHERE q.id = $1 AND a.id = $2`, questionID, answerID, f.taskID).
		Scan(&rawQuestion, &rawAnswer, &linked, &parent, &answered, &runStatus)
	strict := func(raw []byte, out any) error {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		return dec.Decode(out)
	}
	var payload agentquestion.Payload
	if err := strict(rawQuestion, &payload); err != nil {
		t.Fatalf("stored question %s: %v", rawQuestion, err)
	}
	normalized, err := agentquestion.Normalize(payload)
	if err != nil || !reflect.DeepEqual(normalized, payload) {
		t.Fatalf("stored question %s is not a valid normalized card: %v", rawQuestion, err)
	}
	var answer agentquestion.AnswerPayload
	if err := strict(rawAnswer, &answer); err != nil || answer.QuestionCommentID != questionID {
		t.Fatalf("stored answer %s does not answer question %s: %v", rawAnswer, questionID, err)
	}
	if _, err := agentquestion.NormalizeAnswers(payload, answer.Answers); err != nil {
		t.Fatalf("stored answer %s: %v", rawAnswer, err)
	}
	if !answered || linked != answerID || parent != questionID || runStatus != "running" {
		t.Fatalf("answered=%v linked=%s parent=%s run=%s; want the question to record answer %s and the run to keep running",
			answered, linked, parent, runStatus, answerID)
	}
}

// otherRun starts another live run of the requester, in a direct chat, to forge.
func otherRun(t *testing.T, f proposalFixture) string {
	t.Helper()
	taskID, _ := f.chatRun(t, dbfx.ChatSession(t, f.requesterID))
	return taskID
}

func wantRefused(t *testing.T, status, want string) {
	t.Helper()
	if status != want {
		t.Fatalf("refusal = %q, want %q", status, want)
	}
}

// On an issue, a retry from the CLI after the tool, and from the tool after the
// CLI, returns the first proposal; refusals match on both origins, and no
// setting, task, question, answer or message changes.
func TestAgentConfigProposal_CLIAndTaskMCPShareOneIssueProposal(t *testing.T) {
	f := newProposalFixture(t)
	questionID, answerID := f.seedNativeQuestion(t)
	other := otherRun(t, f)
	o := newProposalOrigins(t, f, buildProposalCLI(t))
	f.requireValidAnsweredQuestion(t, questionID, answerID)
	before := f.snapshot(t)

	failover := []string{"--runtime-id", f.claudeRuntime, "--model", "claude-sonnet-5-5", "--thinking-level", "", "--service-tier", "",
		"--custom-args", "[]", "--reason", "Codex quota exhausted"}
	failoverArgs := `"runtime_id":"` + f.claudeRuntime + `","model":"claude-sonnet-5-5",` + cleared + `,"custom_args":[],"reason":"Codex quota exhausted"`

	// MCP first, then CLI.
	first, refused := o.viaMCP(t, failoverArgs)
	if refused != "" || first.Status != "pending" || first.SourceKind != "comment" || first.SourceID != f.commentID || first.TaskID != f.taskID {
		t.Fatalf("tool proposal = %+v %s", first, refused)
	}
	t.Logf("issue MCP first: proposal %s pending on comment %s, run %s", first.ID, first.SourceID, first.TaskID)
	if again, refused := o.viaCLI(t, failover...); refused != "" || again.ID != first.ID {
		t.Fatalf("CLI retry = %+v %s, want %s", again, refused, first.ID)
	}
	t.Logf("issue MCP->CLI retry: same proposal %s", first.ID)
	// CLI first, then MCP, under a request key.
	keyed, refused := o.viaCLI(t, "--thinking-level", "", "--service-tier", "", "--reason", "drop the fast tier", "--request-key", "k1")
	if refused != "" || keyed.ID == first.ID {
		t.Fatalf("keyed CLI proposal = %+v %s", keyed, refused)
	}
	if again, refused := o.viaMCP(t, cleared+`,"reason":"drop the fast tier","request_key":"k1"`); refused != "" || again.ID != keyed.ID {
		t.Fatalf("tool retry = %+v %s, want %s", again, refused, keyed.ID)
	}
	t.Logf("issue CLI->MCP retry: same proposal %s under request_key k1", keyed.ID)

	// The same key with changed input conflicts on either origin.
	_, refused = o.viaCLI(t, "--thinking-level", "", "--service-tier", "", "--reason", "something else", "--request-key", "k1")
	wantRefused(t, refused, "status=409")
	_, refused = o.viaMCP(t, `"thinking_level":"low","service_tier":"","reason":"drop the fast tier","request_key":"k1"`)
	wantRefused(t, refused, "status=409")
	// Omitting service_tier keeps the Codex tier, which Claude's catalog does not list; "" clears it above.
	_, refused = o.viaCLI(t, "--runtime-id", f.claudeRuntime, "--model", "claude-sonnet-5-5", "--thinking-level", "", "--custom-args", "[]", "--reason", "keep tier")
	wantRefused(t, refused, "status=400")
	_, refused = o.viaMCP(t, `"runtime_id":"`+f.claudeRuntime+`","model":"claude-sonnet-5-5","thinking_level":"","custom_args":[],"reason":"keep tier"`)
	wantRefused(t, refused, "status=400")
	// Catalog and credential refusals are the server's, on both origins.
	_, refused = o.viaMCP(t, `"model":"gpt-9",`+cleared+`,"reason":"unknown model"`)
	wantRefused(t, refused, "status=400")
	_, refused = o.viaCLI(t, "--thinking-level", "xhigh", "--reason", "unlisted effort")
	wantRefused(t, refused, "status=400")
	_, refused = o.viaCLI(t, "--model", "mat_abcdefgh12345678", "--reason", "credential")
	wantRefused(t, refused, "status=400")

	// Identity follows the task token: forged headers still land on this run's
	// proposal, and a token without a live run is refused.
	forged := o
	forged.env = []string{"MULTICA_AGENT_ID=" + f.targetID, "MULTICA_TASK_ID=" + other}
	if again, refused := forged.viaCLI(t, failover...); refused != "" || again.ID != first.ID || again.TaskID != f.taskID {
		t.Fatalf("forged-header retry = %+v %s, want %s", again, refused, first.ID)
	}
	stranger := o
	stranger.env = []string{"MULTICA_TOKEN=mat_0000000000000000000000000000000000000000"}
	_, refused = stranger.viaCLI(t, failover...)
	wantRefused(t, refused, "status=401")
	t.Logf("issue refusals: changed key 409 on both, kept tier 400 on both, catalog and credential 400, forged headers -> same proposal, unknown token 401")

	if n := f.proposals(t); n != 2 {
		t.Fatalf("stored proposals = %d, want 2", n)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM agent_config_proposal WHERE target_agent_id = $1 AND status = 'pending' AND source_id = $2`, f.targetID, f.commentID); n != 2 {
		t.Fatalf("pending proposals on the comment = %d, want 2", n)
	}
	if after := f.snapshot(t); after != before {
		t.Fatalf("proposals changed settings, tasks, questions or messages:\nbefore %s\nafter  %s", before, after)
	}
	f.requireValidAnsweredQuestion(t, questionID, answerID)
	t.Logf("issue: 2 pending proposals on the comment; agent, tasks, comments, answered question card and messages unchanged; card valid before and after")
	t.Fatal("RC-286 evidence-only stop: every assertion above passed (removed in the next commit)")
}

// In a direct chat, both retry directions return one proposal bound to the
// run's own message, and nothing in the chat, the issue or the agents changes.
func TestAgentConfigProposal_CLIAndTaskMCPShareOneChatProposal(t *testing.T) {
	f := newProposalFixture(t)
	questionID, answerID := f.seedNativeQuestion(t)
	dm := f
	var messageID string
	dm.taskID, messageID = f.chatRun(t, dbfx.ChatSession(t, f.requesterID))
	o := newProposalOrigins(t, dm, buildProposalCLI(t))
	dm.requireValidAnsweredQuestion(t, questionID, answerID)
	before := f.snapshot(t)

	fromMCP, refused := o.viaMCP(t, `"thinking_level":"medium","reason":"lower effort"`)
	if refused != "" || fromMCP.SourceKind != "chat_message" || fromMCP.SourceID != messageID || fromMCP.TaskID != dm.taskID {
		t.Fatalf("tool proposal = %+v %s, want chat_message %s", fromMCP, refused, messageID)
	}
	t.Logf("DM MCP first: proposal %s pending on chat_message %s, run %s", fromMCP.ID, fromMCP.SourceID, fromMCP.TaskID)
	if again, refused := o.viaCLI(t, "--thinking-level", "medium", "--reason", "lower effort"); refused != "" || again.ID != fromMCP.ID {
		t.Fatalf("CLI retry = %+v %s, want %s", again, refused, fromMCP.ID)
	}
	t.Logf("DM MCP->CLI retry: same proposal %s", fromMCP.ID)
	fromCLI, refused := o.viaCLI(t, "--service-tier", "", "--reason", "drop the fast tier")
	if refused != "" || fromCLI.ID == fromMCP.ID || fromCLI.SourceID != messageID {
		t.Fatalf("CLI proposal = %+v %s", fromCLI, refused)
	}
	if again, refused := o.viaMCP(t, `"service_tier":"","reason":"drop the fast tier"`); refused != "" || again.ID != fromCLI.ID {
		t.Fatalf("tool retry = %+v %s, want %s", again, refused, fromCLI.ID)
	}
	t.Logf("DM CLI->MCP retry: same proposal %s", fromCLI.ID)

	if n := dbfx.Count(t, `SELECT count(*) FROM agent_config_proposal WHERE target_agent_id = $1 AND status = 'pending' AND source_kind = 'chat_message' AND source_id = $2`, f.targetID, messageID); n != 2 || f.proposals(t) != 2 {
		t.Fatalf("pending chat proposals = %d of %d, want 2", n, f.proposals(t))
	}
	if after := f.snapshot(t); after != before {
		t.Fatalf("proposals changed settings, tasks, questions or messages:\nbefore %s\nafter  %s", before, after)
	}
	dm.requireValidAnsweredQuestion(t, questionID, answerID)
	t.Logf("DM: 2 pending proposals on the message; agent, tasks, comments, answered question card and messages unchanged; card valid before and after")
	t.Fatal("RC-286 evidence-only stop: every assertion above passed (removed in the next commit)")
}
