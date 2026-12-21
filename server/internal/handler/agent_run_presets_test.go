package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/runpreset"
)

// setRunPresetPolicy stores one agent's opt-in document in the shared test
// workspace and removes only that agent's entry afterwards.
func setRunPresetPolicy(t *testing.T, agentID, doc string) {
	t.Helper()
	ctx := context.Background()
	if _, err := testPool.Exec(ctx, `
		UPDATE workspace SET settings = jsonb_set(
			coalesce(settings, '{}'::jsonb) || jsonb_build_object('run_presets', coalesce(settings->'run_presets', '{}'::jsonb)),
			ARRAY['run_presets', $2::text], $3::jsonb)
		WHERE id = $1`, testWorkspaceID, agentID, doc); err != nil {
		t.Fatalf("store run preset policy: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(ctx, `UPDATE workspace SET settings = settings #- ARRAY['run_presets', $2::text] WHERE id = $1`, testWorkspaceID, agentID)
	})
}

func runPresetPolicy(runtimeID string) string {
	return `{"revision":"p1","runtime_id":"` + runtimeID + `",
	  "servers":{"a":"write","b":"read"},"required":["a"],
	  "base":[{"id":"a","mode":"read"},{"id":"b","mode":"read"}],
	  "tiers":{
	    "eco":{"revision":"eco-v1","model":"small","effort":"low","servers":{"-remove":["b"]},"timeout_seconds":300},
	    "balanced":{"revision":"balanced-v1","model":"normal","effort":"medium","servers":{"exact":[{"id":"a","mode":"write"}]}},
	    "deep":{"revision":"deep-v1","model":"large","effort":"max","servers":{"+add":[]}}}}`
}

func previewRunPresets(userID, agentID, query string) *httptest.ResponseRecorder {
	req := withURLParam(newRequestAs(userID, http.MethodGet, "/api/agents/"+agentID+"/run-presets"+query, nil), "id", agentID)
	w := httptest.NewRecorder()
	testHandler.PreviewAgentRunPresets(w, req)
	return w
}

func TestPreviewAgentRunPresets(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	cache := withModelListStores(t)
	levels := func(values ...string) *ModelThinking {
		th := &ModelThinking{}
		for _, v := range values {
			th.SupportedLevels = append(th.SupportedLevels, ThinkingLevel{Value: v, Label: v})
		}
		return th
	}
	if err := cache.Put(ctx, testRuntimeID, []ModelEntry{
		{ID: "small", Label: "Small", Thinking: levels("low", "medium")},
		{ID: "normal", Label: "Normal", Thinking: levels("medium", "high")},
		{ID: "large", Label: "Large", Thinking: levels("high")},
	}, nil, true); err != nil {
		t.Fatal(err)
	}

	agentID := createHandlerTestAgent(t, "run-preset-preview-agent", nil)
	if w := previewRunPresets(testUserID, agentID, "?work=routine"); w.Code != http.StatusNotFound {
		t.Fatalf("without opt-in: want 404, got %d %s", w.Code, w.Body.String())
	}
	setRunPresetPolicy(t, agentID, runPresetPolicy(testRuntimeID))

	var before string
	testPool.QueryRow(ctx, `SELECT a.updated_at::text || w.settings::text FROM agent a JOIN workspace w ON w.id = a.workspace_id WHERE a.id = $1`, agentID).Scan(&before)

	w := previewRunPresets(testUserID, agentID, "?work=routine")
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", w.Code, w.Body.String())
	}
	var resp RunPresetPreviewResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.PolicyRevision != "p1" || resp.RuntimeID != testRuntimeID || resp.Work != runpreset.Routine || len(resp.Options) != 3 {
		t.Fatalf("unexpected response %+v", resp)
	}
	got := map[runpreset.Tier]runpreset.Option{}
	for _, o := range resp.Options {
		got[o.Tier] = o
	}
	// No trusted outcome source exists yet, so Eco never becomes available.
	if o := got[runpreset.Eco]; o.State != runpreset.Unavailable || o.Reason != "quality_evidence_missing" || len(o.Servers) != 1 {
		t.Errorf("eco: %+v", o)
	}
	if o := got[runpreset.Balanced]; o.State != runpreset.Available || o.Source != "balanced-v1" || len(o.Servers) != 1 || o.Servers[0].Mode != runpreset.Write {
		t.Errorf("balanced: %+v", o)
	}
	if o := got[runpreset.Deep]; o.State != runpreset.Unsupported || o.Reason != "effort_unsupported" {
		t.Errorf("deep: %+v", o)
	}

	w = previewRunPresets(testUserID, agentID, "?work=protected")
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Options[0].State != runpreset.Locked || resp.Options[1].Reason != "protected_deep_only" {
		t.Errorf("protected work must lock Eco and Balanced: %+v", resp.Options)
	}

	var after string
	testPool.QueryRow(ctx, `SELECT a.updated_at::text || w.settings::text FROM agent a JOIN workspace w ON w.id = a.workspace_id WHERE a.id = $1`, agentID).Scan(&after)
	if before != after {
		t.Error("preview must not write the agent or workspace")
	}

	for _, q := range []string{"", "?work=", "?work=fast", "?work=routine&work=deep", "?work=routine&tier=eco"} {
		if w := previewRunPresets(testUserID, agentID, q); w.Code != http.StatusBadRequest {
			t.Errorf("query %q: want 400, got %d", q, w.Code)
		}
	}

	member := createWorkspaceMemberUser(t, "Run Preset Member", "run-preset-member@multica.test")
	if w := previewRunPresets(member, agentID, "?work=routine"); w.Code != http.StatusForbidden {
		t.Errorf("member without manage rights: want 403, got %d", w.Code)
	}

	foreign := createForeignWorkspaceAgent(t)
	setRunPresetPolicy(t, foreign, runPresetPolicy(testRuntimeID))
	if w := previewRunPresets(testUserID, foreign, "?work=routine"); w.Code != http.StatusNotFound {
		t.Errorf("foreign agent: want 404, got %d", w.Code)
	}

	setRunPresetPolicy(t, agentID, `{"revision":"p1","runtime_id":"r","tiers":{},"budget":1}`)
	if w := previewRunPresets(testUserID, agentID, "?work=routine"); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("unknown policy field: want 422, got %d", w.Code)
	}
}
