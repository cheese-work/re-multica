package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRuntimeHostID(t *testing.T) {
	const machineID = "a0f2b9bb1e994dcaa21ae79a40636746"
	const workspace = "workspace-1"
	host := runtimeHostID(machineID, workspace)
	decoded, err := hex.DecodeString(host)
	if err != nil || len(decoded) != sha256.Size {
		t.Fatal("expected a SHA-256 grouping hint")
	}
	if runtimeHostID("A0F2B9BB-1E99-4DCA-A21A-E79A40636746\n", workspace) != host {
		t.Fatal("equivalent OS identities should group together")
	}
	if runtimeHostID("70f2b9bb1e994dcaa21ae79a40636746", workspace) == host {
		t.Fatal("distinct machine identities should stay separate")
	}
	if runtimeHostID(machineID, "workspace-2") == host {
		t.Fatal("workspaces should receive distinct grouping hints")
	}
	for _, invalid := range []string{"", "uninitialized", "00000000000000000000000000000000"} {
		if runtimeHostID(invalid, workspace) != "" {
			t.Fatal("missing or unusable identity must be omitted")
		}
	}
}

func TestClientRegisterSendsHostID(t *testing.T) {
	const machine = "a0f2b9bb-1e99-4dca-a21a-e79a40636746"
	const workspace = "workspace-1"
	previous := readMachineIDOnce
	readMachineIDOnce = func() string { return machine }
	t.Cleanup(func() { readMachineIDOnce = previous })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			HostID string `json:"host_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode registration: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if want := runtimeHostID(machine, workspace); body.HostID != want {
			t.Errorf("registration host_id = %q, want %q", body.HostID, want)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"runtimes":[]}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	if _, err := client.Register(t.Context(), map[string]any{"workspace_id": workspace}); err != nil {
		t.Fatal(err)
	}
}
