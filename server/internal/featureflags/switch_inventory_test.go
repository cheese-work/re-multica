package featureflags

import (
	"maps"
	"slices"
	"testing"
	"testing/fstest"
)

func TestSwitchInventoryReads(t *testing.T) {
	source := fstest.MapFS{
		"daemon/flags.go": {Data: []byte(`package daemon
import "os"
const gate = "ENV_CONSTANT"
func check() {
	os.Getenv("ENV_LITERAL")
	os.LookupEnv(gate)
	runDiskMode("ENV_HELPER")
	flags.IsEnabled(ctx, "feature_disabled", false)
	_ = settings["workspace_gate"]
}
`)},
		"pkg/db/queries/workspaces.sql": {Data: []byte("SELECT w.settings ->> 'sql_only' FROM workspaces w")},
	}
	got, err := switchReads(source)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ENV_CONSTANT", "ENV_HELPER", "ENV_LITERAL", "feature_disabled", "sql_only", "workspace_gate"}
	if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, want) {
		t.Fatalf("reads = %v, want %v", keys, want)
	}
	for _, key := range want {
		if !missingSwitch(got, map[string]bool{}, key) {
			t.Errorf("%s: unregistered read passed the guard", key)
		}
		if missingSwitch(got, map[string]bool{key: true}, key) {
			t.Errorf("%s: registered read failed the guard", key)
		}
	}
}
