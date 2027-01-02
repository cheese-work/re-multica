package featureflags

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestSwitchInventoryRepository(t *testing.T) {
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
