package daemon

import (
	"crypto/sha256"
	"encoding/hex"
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
