package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/cli"
)

// proposalOrigins submits through the two agent-facing origins against the real
// handler: `multica agent propose-update` builds a cli.AgentConfigProposal from
// flags, and the task-local MCP tool parses its arguments into one. Both go
// through cli.ProposeAgentUpdate with the run's identity, as the auth middleware
// would stamp it from the task token.
type proposalOrigins struct {
	f      proposalFixture
	client *cli.APIClient
}

func newProposalOrigins(t *testing.T, f proposalFixture) proposalOrigins {
	t.Helper()
	router := chi.NewRouter()
	router.Post("/api/agents/{id}/config-proposals", func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-User-ID", testUserID)
		r.Header.Set("X-Actor-Source", "task_token")
		testHandler.CreateAgentConfigProposal(w, r)
	})
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	client := cli.NewAPIClient(srv.URL, testWorkspaceID, "mat_origin_test_token")
	client.AgentID, client.TaskID = f.requesterID, f.taskID
	return proposalOrigins{f: f, client: client}
}

func (o proposalOrigins) cliFlags(t *testing.T, p cli.AgentConfigProposal) (AgentConfigProposalResponse, error) {
	t.Helper()
	return o.decode(t)(cli.ProposeAgentUpdate(context.Background(), o.client, o.f.targetID, p))
}

func (o proposalOrigins) mcpTool(t *testing.T, args string) (AgentConfigProposalResponse, error) {
	t.Helper()
	agentID, p, err := cli.ParseAgentConfigProposalArgs(json.RawMessage(`{"agent_id":"` + o.f.targetID + `",` + args + `}`))
	if err != nil {
		t.Fatalf("parse tool arguments: %v", err)
	}
	return o.decode(t)(cli.ProposeAgentUpdate(context.Background(), o.client, agentID, p))
}

func (o proposalOrigins) decode(t *testing.T) func(json.RawMessage, error) (AgentConfigProposalResponse, error) {
	return func(raw json.RawMessage, err error) (AgentConfigProposalResponse, error) {
		t.Helper()
		var got AgentConfigProposalResponse
		if err == nil {
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("decode %s: %v", raw, err)
			}
		}
		return got, err
	}
}

func wantStatus(t *testing.T, err error, status int) {
	t.Helper()
	var httpErr *cli.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != status {
		t.Fatalf("err = %v, want HTTP %d", err, status)
	}
}

func sp(s string) *string { return &s }

// unchanged is everything a proposal must leave alone on both origins: the
// target's settings and the tasks of both agents (settings), and the issue's
// comments, where native questions live, and the chat's messages.
func (f proposalFixture) unchanged(t *testing.T) string {
	t.Helper()
	var s string
	dbfx.QueryRow(t, `SELECT concat_ws('|', (SELECT count(*) FROM comment WHERE issue_id = $1),
		(SELECT count(*) FROM chat_message m JOIN chat_session c ON c.id = m.chat_session_id WHERE c.agent_id = $2))`,
		f.issueID, f.requesterID).Scan(&s)
	return f.settings(t) + "|" + s
}

// The CLI and the task-local MCP tool submit the same proposal for the same
// change, so a retry through either one returns one pending proposal bound to
// the issue comment, and nothing else changes.
func TestAgentConfigProposal_CLIAndTaskMCPShareOneIssueProposal(t *testing.T) {
	f := newProposalFixture(t)
	o := newProposalOrigins(t, f)
	before := f.unchanged(t)

	fromCLI, err := o.cliFlags(t, cli.AgentConfigProposal{RuntimeID: sp(f.claudeRuntime), Model: sp("claude-sonnet-5-5"),
		ThinkingLevel: sp(""), ServiceTier: sp(""), CustomArgs: &[]string{}, Reason: "Codex quota exhausted"})
	if err != nil || fromCLI.Status != "pending" || fromCLI.SourceKind != "comment" || fromCLI.SourceID != f.commentID || fromCLI.TaskID != f.taskID {
		t.Fatalf("CLI proposal = %+v, %v", fromCLI, err)
	}
	fromMCP, err := o.mcpTool(t, `"runtime_id":"`+f.claudeRuntime+`","model":"claude-sonnet-5-5",`+cleared+`,"custom_args":[],"reason":"Codex quota exhausted"`)
	if err != nil || fromMCP.ID != fromCLI.ID {
		t.Fatalf("MCP retry = %+v, %v; want proposal %s", fromMCP, err, fromCLI.ID)
	}
	again, err := o.cliFlags(t, cli.AgentConfigProposal{RuntimeID: sp(f.claudeRuntime), Model: sp("claude-sonnet-5-5"),
		ThinkingLevel: sp(""), ServiceTier: sp(""), CustomArgs: &[]string{}, Reason: "Codex quota exhausted"})
	if err != nil || again.ID != fromCLI.ID {
		t.Fatalf("CLI retry = %+v, %v; want proposal %s", again, err, fromCLI.ID)
	}

	// Omitting service_tier keeps the Codex tier, which Claude's catalog does
	// not list; "" clears it. Each origin gets the same answer.
	_, err = o.mcpTool(t, `"runtime_id":"`+f.claudeRuntime+`","model":"claude-sonnet-5-5","thinking_level":"","custom_args":[],"reason":"keep tier"`)
	wantStatus(t, err, http.StatusBadRequest)
	_, err = o.cliFlags(t, cli.AgentConfigProposal{RuntimeID: sp(f.claudeRuntime), Model: sp("claude-sonnet-5-5"),
		ThinkingLevel: sp(""), CustomArgs: &[]string{}, Reason: "keep tier"})
	wantStatus(t, err, http.StatusBadRequest)

	// The same key with changed input conflicts on either origin.
	keyed, err := o.mcpTool(t, cleared+`,"reason":"drop the fast tier","request_key":"k1"`)
	if err != nil {
		t.Fatalf("keyed proposal: %v", err)
	}
	if retry, err := o.cliFlags(t, cli.AgentConfigProposal{ThinkingLevel: sp(""), ServiceTier: sp(""), Reason: "drop the fast tier", RequestKey: "k1"}); err != nil || retry.ID != keyed.ID {
		t.Fatalf("keyed CLI retry = %+v, %v; want %s", retry, err, keyed.ID)
	}
	_, err = o.cliFlags(t, cli.AgentConfigProposal{ThinkingLevel: sp(""), ServiceTier: sp(""), Reason: "something else", RequestKey: "k1"})
	wantStatus(t, err, http.StatusConflict)
	_, err = o.mcpTool(t, `"thinking_level":"low","service_tier":"","reason":"drop the fast tier","request_key":"k1"`)
	wantStatus(t, err, http.StatusConflict)

	// Catalog and credential refusals are the server's, on both origins.
	_, err = o.mcpTool(t, `"model":"gpt-9",`+cleared+`,"reason":"unknown model"`)
	wantStatus(t, err, http.StatusBadRequest)
	_, err = o.cliFlags(t, cli.AgentConfigProposal{ThinkingLevel: sp("xhigh"), Reason: "unlisted effort"})
	wantStatus(t, err, http.StatusBadRequest)
	_, err = o.mcpTool(t, `"custom_args":["--search"],"reason":"add an argument"`)
	wantStatus(t, err, http.StatusBadRequest)
	_, err = o.cliFlags(t, cli.AgentConfigProposal{Model: sp("mat_abcdefgh12345678"), Reason: "credential"})
	wantStatus(t, err, http.StatusBadRequest)

	if n := f.proposals(t); n != 2 {
		t.Fatalf("stored proposals = %d, want 2", n)
	}
	if after := f.unchanged(t); after != before {
		t.Fatalf("proposals changed settings, runs, questions or messages:\nbefore %s\nafter  %s", before, after)
	}
}

// A direct-chat run gets the same single proposal from either origin, bound to
// its own message; another run's identity is refused.
func TestAgentConfigProposal_CLIAndTaskMCPShareOneChatProposal(t *testing.T) {
	f := newProposalFixture(t)
	dm := f
	var messageID string
	dm.taskID, messageID = f.chatRun(t, dbfx.ChatSession(t, f.requesterID))
	o := newProposalOrigins(t, dm)
	before := f.unchanged(t)

	fromMCP, err := o.mcpTool(t, `"thinking_level":"medium","reason":"lower effort"`)
	if err != nil || fromMCP.SourceKind != "chat_message" || fromMCP.SourceID != messageID || fromMCP.TaskID != dm.taskID {
		t.Fatalf("MCP proposal = %+v, %v; want chat_message %s", fromMCP, err, messageID)
	}
	fromCLI, err := o.cliFlags(t, cli.AgentConfigProposal{ThinkingLevel: sp("medium"), Reason: "lower effort"})
	if err != nil || fromCLI.ID != fromMCP.ID {
		t.Fatalf("CLI retry = %+v, %v; want proposal %s", fromCLI, err, fromMCP.ID)
	}

	// Forged identity: the target agent never ran this task.
	o.client.AgentID = f.targetID
	_, err = o.mcpTool(t, `"thinking_level":"medium","reason":"lower effort"`)
	wantStatus(t, err, http.StatusForbidden)
	_, err = o.cliFlags(t, cli.AgentConfigProposal{ThinkingLevel: sp("medium"), Reason: "lower effort"})
	wantStatus(t, err, http.StatusForbidden)

	if n := f.proposals(t); n != 1 {
		t.Fatalf("stored proposals = %d, want 1", n)
	}
	if after := f.unchanged(t); after != before {
		t.Fatalf("proposals changed settings, runs, questions or messages:\nbefore %s\nafter  %s", before, after)
	}
}
