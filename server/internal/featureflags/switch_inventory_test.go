package featureflags

import (
	"maps"
	"slices"
	"strings"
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
	os.Getenv(platformGate)
	runDiskMode("ENV_HELPER")
	flags.IsEnabled(ctx, "feature_disabled", false)
	_ = settings["workspace_gate"]
}
`)},
		"daemon/value_linux.go":         {Data: []byte("package daemon; const platformGate = \"ENV_LINUX\"")},
		"daemon/value_other.go":         {Data: []byte("package daemon; const platformGate = \"\"")},
		"pkg/db/queries/workspaces.sql": {Data: []byte("SELECT w.settings ->> 'sql_only' FROM workspaces w")},
	}
	got, err := switchReads(source)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ENV_CONSTANT", "ENV_HELPER", "ENV_LINUX", "ENV_LITERAL", "feature_disabled", "sql_only", "workspace_gate"}
	if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, want) {
		t.Fatalf("reads = %v, want %v", keys, want)
	}
}

func TestSwitchInventoryRegistry(t *testing.T) {
	row := "- **Switch:** `ENV_LITERAL` · server · since 2026-12-20 · review 2027-01-20 · issue RC-1 · by owner · why: check rollout · needs: pass smoke test"
	reads := map[string]string{"ENV_LITERAL": "fixture.go:10", "OTHER": "fixture.sql:9"}
	for _, tc := range []struct {
		name, body, want string
	}{
		{"registered", row + "\n- **Not a switch:** `OTHER` · endpoint", ""},
		{"unregistered", row, "fixture.sql:9: OTHER"},
		{"duplicate", row + "\n" + row, "duplicate switch classification"},
		{"invalid date", strings.Replace(row, "2026-12-20", "2026-02-30", 1), "invalid date"},
		{"missing date", strings.Replace(row, " · review 2027-01-20", "", 1), "malformed switch line"},
		{"no read", strings.Replace(row, "ENV_LITERAL", "MISSING", 1), "MISSING has no source read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger := fstest.MapFS{"feature.md": {Data: []byte(tc.body)}}
			_, err := validateSwitchRegistry(ledger, reads)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}
