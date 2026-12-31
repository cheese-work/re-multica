package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestRuntimeSandboxReportRegisterAndHeartbeat(t *testing.T) {
	daemonID := uuid.NewString()
	now := time.Now().Add(-time.Second).UnixMilli()
	report := protocol.SandboxReport{State: "on", ObservedAtMS: now}
	register := newRequestAs(testUserID, "POST", "/api/daemon/register", map[string]any{
		"workspace_id": testWorkspaceID,
		"daemon_id":    daemonID,
		"runtimes":     []map[string]string{{"type": "claude"}, {"type": "codex"}},
		"sandboxes":    map[string]protocol.SandboxReport{"claude": report},
	})
	var result struct {
		Runtimes []AgentRuntimeResponse `json:"runtimes"`
	}
	testutil.Call(t, testHandler.DaemonRegister, register).Want(http.StatusOK).JSON(&result)
	ids := make(map[string]string)
	for _, runtime := range result.Runtimes {
		ids[runtime.Provider] = runtime.ID
	}
	readState := func(id string) string {
		t.Helper()
		var state string
		err := testPool.QueryRow(context.Background(), `
			SELECT coalesce(metadata->'sandbox'->>'state', '') FROM agent_runtime WHERE id = $1
		`, id).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	if claude, codex := readState(ids["claude"]), readState(ids["codex"]); claude != "on" || codex != "" {
		t.Fatalf("register: Claude %q, Codex %q; wanted on and absent", claude, codex)
	}
	for _, beat := range []struct {
		report protocol.SandboxReport
		want   string
	}{
		{protocol.SandboxReport{State: "off", ObservedAtMS: now + 1}, "off"},
		{report, "off"},
		{protocol.SandboxReport{State: "unknown", ObservedAtMS: now + 2}, "unknown"},
	} {
		req := newOwnerDaemonRequest("POST", "/api/daemon/heartbeat", map[string]any{
			"runtime_ids": []string{ids["claude"], ids["codex"]},
			"sandboxes":   map[string]protocol.SandboxReport{ids["claude"]: beat.report},
		})
		testutil.Call(t, testHandler.DaemonHeartbeat, req).Want(http.StatusOK)
		if claude, codex := readState(ids["claude"]), readState(ids["codex"]); claude != beat.want || codex != "" {
			t.Fatalf("after %+v: Claude %q, Codex %q; wanted %q and absent", beat.report, claude, codex, beat.want)
		}
	}
}
