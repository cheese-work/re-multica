package daemon

import (
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
)

func TestDaemonSwitchReportMatchesRegistry(t *testing.T) {
	t.Setenv("MULTICA_DAEMON_DISK_RESERVATION", "on")
	t.Setenv("MULTICA_DAEMON_RUN_FOLDER_LIMIT", "")
	t.Setenv("MULTICA_GC_FINISHED_CHECKOUTS", "")
	report := (&Daemon{}).switchReport()
	if report["MULTICA_DAEMON_DISK_RESERVATION"] != featureflags.On ||
		report["MULTICA_DAEMON_RUN_FOLDER_LIMIT"] != featureflags.LogOnly ||
		report["MULTICA_GC_FINISHED_CHECKOUTS"] != featureflags.LogOnly ||
		report["MULTICA_TASK_CACHE_ISOLATION"] != featureflags.Off {
		t.Fatalf("unexpected switch report: %v", report)
	}
	sanitized := featureflags.SanitizeMachineSwitches(report)
	if len(sanitized) != len(report) {
		t.Fatalf("unregistered or invalid machine switch in report: %v", report)
	}
	for _, item := range featureflags.SwitchRegistry() {
		if _, ok := sanitized[item.Key]; item.Kind == "machine" && !ok {
			t.Errorf("registered machine switch %s is missing from report", item.Key)
		}
	}
}
