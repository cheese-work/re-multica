package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// RC-599: one agent per role. "<name> (<suffix>)" beside an active "<name>" is
// rejected unless the caller opts in with allow_role_variant.
func TestAgentRoleVariantGuard(t *testing.T) {
	const base = "rc599-reviewer"
	createHandlerTestAgent(t, base, []byte(`{}`))
	runtimeID := handlerTestRuntimeID(t)
	t.Cleanup(func() {
		dbfx.Exec(t, `DELETE FROM agent WHERE workspace_id = $1 AND name LIKE 'rc599-%'`, testWorkspaceID)
	})

	create := func(body map[string]any) *httptest.ResponseRecorder {
		body["runtime_id"] = runtimeID
		w := httptest.NewRecorder()
		testHandler.CreateAgent(w, newRequest(http.MethodPost, "/api/agents", body))
		return w
	}
	rename := func(id string, body map[string]any) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		testHandler.UpdateAgent(w, withURLParam(newRequest(http.MethodPut, "/api/agents/"+id, body), "id", id))
		return w
	}
	restore := func(id string, body any) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		testHandler.RestoreAgent(w, withURLParam(newRequest(http.MethodPost, "/api/agents/"+id+"/restore", body), "id", id))
		return w
	}
	want := func(label string, w *httptest.ResponseRecorder, code int) {
		t.Helper()
		if w.Code != code {
			t.Fatalf("%s: status %d, want %d: %s", label, w.Code, code, w.Body.String())
		}
	}
	rejected := func(label string, w *httptest.ResponseRecorder) {
		t.Helper()
		want(label, w, http.StatusConflict)
		for _, part := range []string{base, "runtime order", "run preset", "--allow-role-variant"} {
			if !strings.Contains(w.Body.String(), part) {
				t.Fatalf("%s: error lacks %q: %s", label, part, w.Body.String())
			}
		}
	}

	rejected("create variant", create(map[string]any{"name": base + " (Helium High)"}))
	rejected("create variant, other case and padding", create(map[string]any{"name": "RC599-Reviewer (Gemini) "}))
	want("control: opt-in", create(map[string]any{"name": base + " (ordered)", "allow_role_variant": true}), http.StatusCreated)
	want("control: agent copy default", create(map[string]any{"name": base + " (copy)"}), http.StatusCreated)
	want("control: web duplicate default", create(map[string]any{"name": base + " (Copy)"}), http.StatusCreated)
	want("control: no active base", create(map[string]any{"name": "rc599-solo (Codex)"}), http.StatusCreated)

	other := createHandlerTestAgent(t, "rc599-other", []byte(`{}`))
	rejected("rename to variant", rename(other, map[string]any{"name": base + " (Codex)"}))
	want("control: rename opt-in", rename(other, map[string]any{"name": base + " (Codex)", "allow_role_variant": true}), http.StatusOK)
	want("control: existing variant keeps its name", rename(other, map[string]any{"name": base + " (Codex)", "description": "edited"}), http.StatusOK)

	self := createHandlerTestAgent(t, "rc599-self", []byte(`{}`))
	want("control: suffix own name", rename(self, map[string]any{"name": "rc599-self (v2)"}), http.StatusOK)

	archived := createHandlerTestAgent(t, base+" (archived)", []byte(`{}`))
	dbfx.Exec(t, `UPDATE agent SET archived_at = now() WHERE id = $1`, archived)
	rejected("restore variant", restore(archived, nil))
	want("control: restore opt-in", restore(archived, map[string]any{"allow_role_variant": true}), http.StatusOK)
}
