package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// daemon:register fans out to every member of the workspace, so it must not
// carry runtime rows: a private runtime's details are only readable by the
// members its owner allows.
func TestDaemonRegister_RefreshEventCarriesNoRuntimeRows(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	daemonID := "register-event-" + uuid.NewString()
	runtimeID := dbfx.Runtime(t, "private register event runtime", testutil.Cols{
		"daemon_id": daemonID, "provider": "claude", "runtime_mode": "local",
		"owner_id": testUserID, "visibility": "private",
	})

	h := *testHandler
	h.Bus = events.New()
	var refreshes []events.Event
	h.Bus.Subscribe(protocol.EventDaemonRegister, func(event events.Event) {
		refreshes = append(refreshes, event)
	})

	testutil.Call(t, h.DaemonRegister, registerAs(testUserID, daemonID)).Want(http.StatusOK)

	if len(refreshes) != 1 {
		t.Fatalf("daemon:register events = %d, want 1", len(refreshes))
	}
	payload, ok := refreshes[0].Payload.(map[string]any)
	if !ok {
		t.Fatalf("payload = %#v, want a map", refreshes[0].Payload)
	}
	if len(payload) != 1 || payload["action"] != "register" {
		t.Fatalf("workspace-wide event payload = %#v, want only {action: register} (private runtime %s)", payload, runtimeID)
	}
}

func TestDaemonRegister_PersistsHostIDWithoutMergingDaemons(t *testing.T) {
	firstDaemon := uuid.NewString()
	secondDaemon := uuid.NewString()
	hostID := strings.Repeat("ab", 32)
	register := func(daemonID, claimedHostID string) AgentRuntimeResponse {
		t.Helper()
		body := map[string]any{
			"workspace_id": testWorkspaceID,
			"daemon_id":    daemonID,
			"host_id":      claimedHostID,
			"runtimes":     []map[string]string{{"name": "Claude", "type": "claude"}},
		}
		req := newRequestAs(testUserID, "POST", "/api/daemon/register", body)
		var result struct {
			Runtimes []AgentRuntimeResponse `json:"runtimes"`
		}
		testutil.Call(t, testHandler.DaemonRegister, req).Want(http.StatusOK).JSON(&result)
		if len(result.Runtimes) != 1 {
			t.Fatalf("registered %d runtimes, want 1", len(result.Runtimes))
		}
		return result.Runtimes[0]
	}

	first := register(firstDaemon, hostID)
	second := register(secondDaemon, strings.ToUpper(hostID))
	if first.ID == second.ID {
		t.Fatal("registration merged different daemons")
	}
	for _, rt := range []AgentRuntimeResponse{first, second} {
		if got := rt.Metadata.(map[string]any)["host_id"]; got != hostID {
			t.Fatalf("host_id = %v, want %s", got, hostID)
		}
	}
	legacy := register(firstDaemon, "invalid")
	if got := legacy.Metadata.(map[string]any)["host_id"]; got != nil || legacy.ID != first.ID {
		t.Fatalf("invalid host report should clear the hint and preserve the registered runtime: %+v", legacy)
	}
}
