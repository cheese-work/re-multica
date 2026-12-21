package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const proposalTestAgent = "6f1c3a52-6a42-4c8e-9a7e-0d2f4b8c1e11"

func proposalPtr[T any](v T) *T { return &v }

// The submitter sends only the chosen fields, so the server can tell a kept
// value (omitted) from a cleared one ("" or []), with the run's identity.
func TestProposeAgentUpdateSendsOnlyChosenFields(t *testing.T) {
	var gotPath, gotBody string
	var gotHeader http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotPath, gotBody, gotHeader = r.Method+" "+r.URL.Path, string(body), r.Header.Clone()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"p1","status":"pending"}`))
	}))
	defer srv.Close()
	client := NewAPIClient(srv.URL, "ws-1", "mat_task_token_123")
	client.AgentID, client.TaskID = "agent-1", "task-1"

	out, err := ProposeAgentUpdate(context.Background(), client, strings.ToUpper(proposalTestAgent), AgentConfigProposal{
		Model: proposalPtr(""), ServiceTier: proposalPtr("priority"), CustomArgs: proposalPtr([]string{}), Reason: "quota",
	})
	if err != nil {
		t.Fatalf("ProposeAgentUpdate: %v", err)
	}
	if string(out) != `{"id":"p1","status":"pending"}` {
		t.Fatalf("response = %s", out)
	}
	if want := "POST /api/agents/" + proposalTestAgent + "/config-proposals"; gotPath != want {
		t.Fatalf("request = %s, want %s", gotPath, want)
	}
	if want := `{"model":"","service_tier":"priority","custom_args":[],"reason":"quota"}`; gotBody != want {
		t.Fatalf("body = %s, want %s", gotBody, want)
	}
	if gotHeader.Get("Authorization") != "Bearer mat_task_token_123" || gotHeader.Get("X-Agent-ID") != "agent-1" || gotHeader.Get("X-Task-ID") != "task-1" {
		t.Fatalf("run identity headers = %v", gotHeader)
	}
}

// Only an agent UUID reaches the URL, so no argument can steer the request
// to another path.
func TestProposeAgentUpdateRefusesNonUUIDTargets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	}))
	defer srv.Close()
	client := NewAPIClient(srv.URL, "ws-1", "mat_x")
	for _, id := range []string{"", "..", "../../workspaces", "reviewer?x=1", proposalTestAgent + "/x"} {
		if _, err := ProposeAgentUpdate(context.Background(), client, id, AgentConfigProposal{Reason: "r"}); err == nil {
			t.Fatalf("agent id %q was accepted", id)
		}
	}
}

// A server refusal comes back as the HTTP error, without the token.
func TestProposeAgentUpdateReturnsServerRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"request_key was already used for a different proposal in this run"}`))
	}))
	defer srv.Close()
	_, err := ProposeAgentUpdate(context.Background(), NewAPIClient(srv.URL, "", "mat_secret_value"), proposalTestAgent, AgentConfigProposal{Reason: "r"})
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusConflict {
		t.Fatalf("err = %v, want HTTP 409", err)
	}
	if strings.Contains(err.Error(), "mat_secret_value") {
		t.Fatalf("error leaks the token: %v", err)
	}
}

// Tool arguments map onto the same proposal the CLI flags build.
func TestParseAgentConfigProposalArgs(t *testing.T) {
	id, got, err := ParseAgentConfigProposalArgs(json.RawMessage(`{"agent_id":"` + proposalTestAgent +
		`","runtime_id":"rt","thinking_level":"","custom_args":[],"reason":"quota","request_key":"k"}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := AgentConfigProposal{RuntimeID: proposalPtr("rt"), ThinkingLevel: proposalPtr(""), CustomArgs: proposalPtr([]string{}), Reason: "quota", RequestKey: "k"}
	if id != proposalTestAgent || !reflect.DeepEqual(got, want) {
		t.Fatalf("parse = %q %+v, want %+v", id, got, want)
	}
	if body, _ := json.Marshal(got); string(body) != `{"runtime_id":"rt","thinking_level":"","custom_args":[],"reason":"quota","request_key":"k"}` {
		t.Fatalf("re-encoded body = %s", body)
	}

	for name, raw := range map[string]string{
		"not an object":   `["x"]`,
		"null arguments":  `null`,
		"missing agent":   `{"reason":"r"}`,
		"agent not text":  `{"agent_id":7,"reason":"r"}`,
		"unknown field":   `{"agent_id":"a","reason":"r","mcp_config":{}}`,
		"token field":     `{"agent_id":"a","reason":"r","token":"mat_abc"}`,
		"null model":      `{"agent_id":"a","reason":"r","model":null}`,
		"null args":       `{"agent_id":"a","reason":"r","custom_args":null}`,
		"args not a list": `{"agent_id":"a","reason":"r","custom_args":"[]"}`,
		"two agents":      `{"agent_id":"a","reason":"r","agent_id":"b"}`,
		"two models":      `{"agent_id":"a","reason":"r","model":"x","model":""}`,
		"upper-case key":  `{"agent_id":"a","reason":"r","MODEL":""}`,
		"mixed-case key":  `{"Agent_ID":"a","reason":"r"}`,
		"trailing value":  `{"agent_id":"a","reason":"r"} {}`,
	} {
		if _, _, err := ParseAgentConfigProposalArgs(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: %s was accepted", name, raw)
		}
	}
}

// Parse errors are fixed text: a credential-shaped argument name or value
// never reaches an error, and through it a log or tool result.
func TestParseAgentConfigProposalArgsNeverEchoesInput(t *testing.T) {
	const marker = "mat_SYNTHETICMARKER0123456789"
	for _, raw := range []string{
		`{"agent_id":"a","reason":"r","` + marker + `":null}`,
		`{"agent_id":"a","reason":"r","` + marker + `":"x"}`,
		`{"agent_id":"a","reason":"r","model":"` + marker + `","model":""}`,
		`{"agent_id":"a","reason":"r","custom_args":"` + marker + `"}`,
		`{"agent_id":"a","reason":"r"} "` + marker + `"`,
		`{"agent_id":"a","reason":"` + marker,
	} {
		_, _, err := ParseAgentConfigProposalArgs(json.RawMessage(raw))
		if err == nil || strings.Contains(err.Error(), "SYNTHETICMARKER") {
			t.Fatalf("%s: err = %v", raw, err)
		}
	}
}
