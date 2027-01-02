package featureflags

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// Run explicitly while the existing readers are being classified:
// SWITCH_INVENTORY_CHECK=1 go test ./internal/featureflags -run '^TestSwitchInventoryRepository$'
func TestSwitchInventoryRepository(t *testing.T) {
	if os.Getenv("SWITCH_INVENTORY_CHECK") == "" {
		t.Skip("initial switch inventory is being classified")
	}
	reads, err := switchReads(os.DirFS("../.."))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := validateSwitchRegistry(os.DirFS("../../../fork-features"), reads)
	if err != nil {
		t.Fatal(err)
	}

	const snapshot = "switches.json"
	want, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if os.Getenv("SWITCH_INVENTORY_GENERATE") == "1" {
		if err := os.WriteFile(snapshot, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("stale switch inventory: rerun with SWITCH_INVENTORY_GENERATE=1")
	}
}
