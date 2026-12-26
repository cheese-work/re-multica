package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func runtimeOrderRequest(actorID, method, agentID string, entries any) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	var body any
	if entries != nil {
		body = map[string]any{"entries": entries}
	}
	req := withURLParam(newRequestAs(actorID, method, "/api/agents/"+agentID+"/runtime-order", body), "id", agentID)
	if method == http.MethodPut {
		testHandler.PutAgentRuntimeOrder(w, req)
	} else {
		testHandler.GetAgentRuntimeOrder(w, req)
	}
	return w
}

func TestRuntimeOrderSaveAndRead(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	enableAgentSecretsForTest(t, 0x51)
	first, ownerID, _ := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, ownerID)
	second := fx.Runtime(t, "second machine", testutil.Cols{"owner_id": ownerID, "provider": "claude", "status": "offline"})
	agentID := fx.Agent(t, "order-agent", first, testutil.Cols{"owner_id": ownerID, "model": "before"})
	fx.Cleanup(t, `DELETE FROM agent_runtime_pool_member WHERE agent_id = $1`, agentID)
	fx.Cleanup(t, `DELETE FROM agent_runtime_move WHERE agent_id = $1`, agentID)
	const secret = "order-secret-0002"
	entries := []map[string]any{
		{"runtime_id": first, "model": "model-a"},
		{"runtime_id": second, "model": "model-b", "custom_args": []string{"--api-key", secret}},
	}
	decode := func(w *httptest.ResponseRecorder) (out RuntimeOrderResponse) {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("got %d: %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("the response shows a credential")
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := decode(runtimeOrderRequest(ownerID, http.MethodPut, agentID, entries))
	if len(got.Entries) != 2 || got.Entries[0].RuntimeID != first || got.Entries[1].Model != "model-b" ||
		got.Entries[0].Blocked != "" || got.Entries[1].Blocked != service.RuntimeMoveOffline || got.Enabled || got.Held {
		t.Fatalf("saved order = %+v", got)
	}
	var agentModel, stored string
	if err := testPool.QueryRow(t.Context(), `SELECT a.model, p.custom_args::text FROM agent a JOIN agent_runtime_pool_member p ON p.agent_id = a.id AND p.runtime_id = $2 WHERE a.id = $1`,
		agentID, second).Scan(&agentModel, &stored); err != nil || agentModel != "model-a" || strings.Contains(stored, secret) {
		t.Fatalf("agent model %q, stored args %s (err %v); want the first entry's model and no plaintext", agentModel, stored, err)
	}

	// Echoing the masked arguments back in another order keeps the real ones.
	got = decode(runtimeOrderRequest(ownerID, http.MethodPut, agentID, []RuntimeOrderEntry{got.Entries[1], got.Entries[0]}))
	if got.Entries[0].RuntimeID != second {
		t.Fatalf("reordered = %+v", got.Entries)
	}
	full, err := testHandler.runtimeOrder(t.Context(), mustAgent(t, agentID))
	if err != nil || len(full.Entries[0].CustomArgs) != 2 || full.Entries[0].CustomArgs[1] != secret {
		t.Fatalf("args after an echo = %v (err %v)", full.Entries[0].CustomArgs, err)
	}

	// A manual change shows as a hold, and saving again ends it.
	fx.Exec(t, `INSERT INTO agent_runtime_move (agent_id, workspace_id, to_runtime_id, reason, applied) VALUES ($1, $2, $3, 'manual', true)`, agentID, testWorkspaceID, first)
	if got = decode(runtimeOrderRequest(ownerID, http.MethodGet, agentID, nil)); !got.Held || got.LastMove == nil {
		t.Fatalf("after a manual change: %+v, want held", got)
	}
	if got = decode(runtimeOrderRequest(ownerID, http.MethodPut, agentID, entries)); got.Held {
		t.Fatal("saving the order did not end the hold")
	}
	if got = decode(runtimeOrderRequest(ownerID, http.MethodPut, agentID, []any{})); len(got.Entries) != 0 {
		t.Fatalf("cleared order = %+v", got.Entries)
	}
}

// A list loaded before someone changed the agent must not bring the old settings
// back when only the order was edited.
func TestRuntimeOrderKeepsNewerSettings(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	first, ownerID, _ := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, ownerID)
	second := fx.Runtime(t, "second machine", testutil.Cols{"owner_id": ownerID, "provider": "claude"})
	third := fx.Runtime(t, "third machine", testutil.Cols{"owner_id": ownerID, "provider": "claude"})
	agentID := fx.Agent(t, "newer-settings-agent", first, testutil.Cols{"owner_id": ownerID})
	fx.Cleanup(t, `DELETE FROM agent_runtime_pool_member WHERE agent_id = $1`, agentID)
	fx.Cleanup(t, `DELETE FROM agent_runtime_move WHERE agent_id = $1`, agentID)
	entry := func(id, model string, keep bool) map[string]any {
		return map[string]any{"runtime_id": id, "model": model, "custom_args": []string{"--" + model}, "keep_settings": keep}
	}
	save := func(entries ...any) {
		t.Helper()
		if w := runtimeOrderRequest(ownerID, http.MethodPut, agentID, entries); w.Code != http.StatusOK {
			t.Fatalf("got %d: %s", w.Code, w.Body.String())
		}
	}
	want := func(models ...string) {
		t.Helper()
		a := mustAgent(t, agentID)
		got, err := testHandler.runtimeOrder(t.Context(), a)
		if err != nil || len(got.Entries) != len(models) {
			t.Fatalf("order = %+v (err %v), want %v", got.Entries, err, models)
		}
		for i, m := range models {
			if e := got.Entries[i]; e.Model != m || len(e.CustomArgs) != 1 || e.CustomArgs[0] != "--"+m {
				t.Errorf("entry %d = %q %v, want %q", i, e.Model, e.CustomArgs, m)
			}
		}
	}
	save(entry(first, "old-a", false), entry(second, "old-b", false))
	fx.Exec(t, `UPDATE agent SET model = 'new-a', custom_args = '["--new-a"]' WHERE id = $1`, agentID)
	fx.Exec(t, `UPDATE agent_runtime_pool_member SET model = 'new-b', custom_args = '["--new-b"]' WHERE agent_id = $1 AND runtime_id = $2`, agentID, second)

	// Reordered from the old list; an entry the server does not know is new.
	save(entry(second, "old-b", true), entry(first, "old-a", true), entry(third, "c", true))
	want("new-b", "new-a", "c")
	if m := mustAgent(t, agentID).Model.String; m != "new-a" {
		t.Fatalf("agent model = %q, want the newer one", m)
	}
	// Settings the user did edit are saved.
	save(entry(first, "edited", false), entry(second, "old-b", true))
	want("edited", "new-b")
	// The agent was moved by hand to a runtime outside the list; adding that one
	// keeps the settings the agent has there.
	fx.Exec(t, `UPDATE agent SET runtime_id = $2, model = 'by-hand', custom_args = '["--by-hand"]' WHERE id = $1`, agentID, third)
	save(entry(first, "edited", true), entry(third, "", true))
	want("edited", "by-hand")
	if m := mustAgent(t, agentID).Model.String; m != "by-hand" {
		t.Fatalf("agent model = %q, want the one set by hand", m)
	}
}

func TestRuntimeOrderRefusals(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	first, ownerID, plainMember := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, ownerID)
	theirs := fx.Runtime(t, "private machine", testutil.Cols{"owner_id": plainMember, "visibility": "private"})
	cloud := fx.Runtime(t, "managed", testutil.Cols{"owner_id": ownerID, "provider": "qoder_cloud"})
	other := fx.Runtime(t, "other machine", testutil.Cols{"owner_id": ownerID, "provider": "claude"})
	agentID := fx.Agent(t, "refusal-agent", first, testutil.Cols{"owner_id": ownerID})
	fx.Cleanup(t, `DELETE FROM agent_runtime_pool_member WHERE agent_id = $1`, agentID)
	entry := func(id string) map[string]any { return map[string]any{"runtime_id": id} }
	for name, tt := range map[string]struct {
		actor   string
		entries any
		code    int
	}{
		"not the agent owner":            {plainMember, []any{entry(first)}, http.StatusForbidden},
		"private runtime of someone":     {ownerID, []any{entry(first), entry(theirs)}, http.StatusForbidden},
		"managed cloud runtime":          {ownerID, []any{entry(first), entry(cloud)}, http.StatusBadRequest},
		"current runtime missing":        {ownerID, []any{entry(other)}, http.StatusBadRequest},
		"listed twice":                   {ownerID, []any{entry(first), entry(first)}, http.StatusBadRequest},
		"no list":                        {ownerID, nil, http.StatusBadRequest},
		"thinking level the CLI rejects": {ownerID, []any{entry(first), map[string]any{"runtime_id": other, "thinking_level": "bogus"}}, http.StatusBadRequest},
	} {
		if w := runtimeOrderRequest(tt.actor, http.MethodPut, agentID, tt.entries); w.Code != tt.code {
			t.Errorf("%s: got %d %s, want %d", name, w.Code, w.Body.String(), tt.code)
		}
	}
	if n := fx.Count(t, `SELECT count(*) FROM agent_runtime_pool_member WHERE agent_id = $1`, agentID); n != 0 {
		t.Fatalf("a refused save stored %d entries", n)
	}
}

func mustAgent(t *testing.T, id string) db.Agent {
	t.Helper()
	a, err := testHandler.Queries.GetAgent(t.Context(), util.MustParseUUID(id))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAgentListRuntimeOrder(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	first, ownerID, plainID := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, ownerID)
	second := fx.Runtime(t, "list backup machine", testutil.Cols{"owner_id": ownerID, "provider": "claude", "status": "offline"})
	cols := testutil.Cols{"owner_id": ownerID, "model": "current", "visibility": "workspace", "permission_mode": "public_to"}
	ordered := fx.Agent(t, "list-ordered", first, cols)
	bare := fx.Agent(t, "list-bare", first, cols)
	// The whole workspace may see them, so what the plain member misses below
	// is the order alone.
	for _, agentID := range []string{ordered, bare} {
		fx.Exec(t, `INSERT INTO agent_invocation_target (agent_id, target_type, target_id) VALUES ($1, 'workspace', $2)`, agentID, testWorkspaceID)
		fx.Cleanup(t, `DELETE FROM agent_invocation_target WHERE agent_id = $1`, agentID)
	}
	fx.Cleanup(t, `DELETE FROM agent_runtime_pool_member WHERE agent_id = $1`, ordered)
	fx.Cleanup(t, `DELETE FROM agent_runtime_move WHERE agent_id = $1`, ordered)
	for i, runtimeID := range []string{first, second} {
		fx.Exec(t, `INSERT INTO agent_runtime_pool_member (agent_id, runtime_id, workspace_id, position, model, authorized_by) VALUES ($1, $2, $3, $4, 'saved', $5)`,
			ordered, runtimeID, testWorkspaceID, i, ownerID)
	}
	fx.Exec(t, `INSERT INTO agent_runtime_move (agent_id, workspace_id, to_runtime_id, reason, applied) VALUES ($1, $2, $3, 'manual', true)`, ordered, testWorkspaceID, first)

	list := func(actorID, actorSource string) map[string]*ListedRuntimeOrder {
		t.Helper()
		w := httptest.NewRecorder()
		req := newRequestAs(actorID, http.MethodGet, "/api/agents", nil)
		if actorSource != "" {
			req.Header.Set("X-Actor-Source", actorSource)
		}
		testHandler.ListAgents(w, req)
		var agents []AgentResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &agents) != nil {
			t.Fatalf("got %d: %s", w.Code, w.Body.String())
		}
		out := map[string]*ListedRuntimeOrder{}
		for _, a := range agents {
			if a.ID == ordered || a.ID == bare {
				out[a.ID] = a.RuntimeOrder
			}
		}
		if len(out) != 2 {
			t.Fatalf("listed %d of the two agents", len(out))
		}
		return out
	}

	got := list(ownerID, "")
	order := got[ordered]
	if order == nil || !order.Held || order.LastMove == nil || len(order.Entries) != 2 ||
		order.Entries[0].Model != "current" || order.Entries[1].Model != "saved" || order.Entries[1].Blocked != service.RuntimeMoveOffline {
		t.Fatalf("listed order = %+v", order)
	}
	if got[bare] == nil || len(got[bare].Entries) != 0 {
		t.Fatalf("an agent without an order = %+v, want an empty one", got[bare])
	}
	for name, hidden := range map[string]map[string]*ListedRuntimeOrder{"another member": list(plainID, ""), "a machine credential": list(ownerID, "task_token")} {
		if hidden[ordered] != nil || hidden[bare] != nil {
			t.Fatalf("%s sees an order: %+v", name, hidden[ordered])
		}
	}

	// The list must judge the provider with the same clock as the sweep.
	fx.Cleanup(t, `DELETE FROM agent_task_queue WHERE agent_id = $1`, bare)
	fx.Exec(t, `INSERT INTO agent_task_queue (agent_id, runtime_id, status, completed_at, failure_reason)
		VALUES ($1, $2, 'failed', now(), 'agent_error.provider_quota_limit')`, bare, first)
	if entry := list(ownerID, "")[ordered].Entries[0]; entry.Blocked != service.RuntimeMoveExhausted {
		t.Fatalf("listed entry after a quota failure = %+v", entry)
	}
}
