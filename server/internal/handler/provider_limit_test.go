package handler

import (
	"encoding/json"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"testing"
)

func TestProviderLimitApproval(t *testing.T) {
	ws := db.Workspace{Settings: []byte(`{"runtime_fallback_enabled":true}`)}
	for _, raw := range []string{`{"enabled":false}`, `{"enabled":true,"claude":{"mode":"saver","reason":"capacity","until":"2099-01-01T00:00:00Z"}}`} {
		_, params, err := testHandler.prepareWorkspaceConfigPatch(t.Context(), nil, nil, ws, workspaceConfigPatch{Limits: json.RawMessage(raw)})
		if err != nil || !json.Valid(params.Settings) {
			t.Fatal(raw, err)
		}
	}
	for _, raw := range []string{`{}`, `{"enabled":true,"codex":{"mode":"stop","reason":"capacity"}}`, `{"enabled":true,"codex":{"mode":"stop","reason":"capacity","until":"2000-01-01T00:00:00Z"}}`, `{"enabled":true,"claude":{"mode":"stop","reason":"","until":"2099-01-01T00:00:00Z"}}`} {
		if validateProviderLimits([]byte(raw)) == nil {
			t.Fatal(raw)
		}
	}
}
