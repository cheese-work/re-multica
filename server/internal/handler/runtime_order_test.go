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
