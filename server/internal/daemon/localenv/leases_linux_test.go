package localenv

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAuditPreviewLeases(t *testing.T) {
	now := time.Now()
	pid := os.Getpid()
	process := inspectPreviewProcess(pid)
	if process == nil {
		t.Fatal("cannot inspect test process")
	}
	for _, tc := range []struct {
		id, want string
		edit     func(*record)
	}{
		{"expired", "would_stop_leader", nil},
		{"retained", "retained", func(r *record) { r.ExpiresAt = now.Add(time.Hour) }},
		{"legacy", "unverified", func(r *record) { r.Process = nil }},
		{"reused-pid", "unverified", func(r *record) { r.Process.StartTicks++ }},
		{"different-boot", "unverified", func(r *record) { r.Process.BootID = "previous-boot" }},
		{"different-pid-namespace", "unverified", func(r *record) { r.Process.PIDNamespace = "other" }},
		{"unknown-owner", "unverified", func(r *record) { r.TaskID = "" }},
		{"already-stopped", "", func(r *record) { r.State = StateStopped }},
	} {
		t.Run(tc.id, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, tc.id)
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			rec := record{ID: tc.id, TaskID: "run", IssueID: "issue", WorkspaceID: "workspace",
				State: StateRunning, PID: pid, ExpiresAt: now}
			identity := process.Identity
			rec.Process = &identity
			if tc.edit != nil {
				tc.edit(&rec)
			}
			path := filepath.Join(dir, stateFile)
			data, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			rows, err := AuditPreviewLeases(root, now)
			if err != nil {
				t.Fatal(err)
			}
			var found bool
			for _, row := range rows {
				if row.ID != tc.id {
					continue
				}
				found = true
				if row.Decision != tc.want || (row.LeaderRSSBytes != nil) != (tc.want == "would_stop_leader") {
					t.Fatalf("unexpected audit row: %+v", row)
				}
			}
			if found != (tc.want != "") {
				t.Fatalf("audit row present = %t, want decision %q", found, tc.want)
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(data) {
				t.Fatalf("audit changed persisted state: %v", err)
			}
		})
	}
}
