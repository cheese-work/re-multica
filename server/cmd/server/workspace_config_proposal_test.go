package main

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
)

func TestWorkspaceConfigProposalRouter(t *testing.T) {
	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	runtime := f.Runtime(t, "Workspace proposal fixture")
	agent := f.Agent(t, "Workspace proposal requester", runtime)
	issue := f.Issue(t, "Update workspace context")
	comment := f.Comment(t, issue, "Please update shared instructions")
	task := f.Task(t, agent, dbfx.Cols{
		"status": "running", "runtime_id": runtime, "issue_id": issue,
		"originator_user_id": testUserID, "accountable_user_id": testUserID, "trigger_comment_id": comment,
	})
	f.Cleanup(t, "DELETE FROM agent_config_proposal WHERE task_id = $1", task)
	token := mintAgentTaskToken(t, agent, task, testUserID)
	for _, mode := range []string{"off", "log"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("MULTICA_CONFIG_WRITE_MODE", mode)
			t.Setenv("MULTICA_CONFIG_APPROVAL_GENERATION", "workspace-config-router")
			router := NewRouter(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil)
			call := func(path, method, bearer string, body any) *dbfx.Response {
				req := dbfx.JSONRequest(method, "/api/workspaces/"+testWorkspaceID+path, body)
				req.Header.Set("Authorization", "Bearer "+bearer)
				req.Header.Set("X-Workspace-ID", testWorkspaceID)
				return dbfx.Call(t, router.ServeHTTP, req)
			}
			before := call("", http.MethodGet, testToken, nil).Want(http.StatusOK).Body.Bytes()
			change := map[string]any{"context": "Check the issue before writing code.", "reason": "Set shared instructions", "request_key": mode}
			for _, method := range []string{http.MethodPut, http.MethodPatch} {
				call("", method, token, change).Want(http.StatusForbidden)
			}
			call("/config-proposals", http.MethodPost, testToken, change).Want(http.StatusForbidden)
			proposal := call("/config-proposals", http.MethodPost, token, change).Want(http.StatusCreated).Map()
			if proposal["source_id"] != comment || proposal["operation"] != "workspace.settings.patch.v1" {
				t.Fatalf("unexpected proposal: %v", proposal)
			}
			path := "/confirmations/" + proposal["id"].(string)
			call(path+"/passkey-begin", http.MethodPost, token, nil).Want(http.StatusForbidden)
			if after := call("", http.MethodGet, testToken, nil).Want(http.StatusOK).Body.Bytes(); !bytes.Equal(before, after) {
				t.Fatal("proposing a change wrote workspace settings")
			}
		})
	}
}
