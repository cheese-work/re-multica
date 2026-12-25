package daemon

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

func stubRunTempSweep(t *testing.T, calls *[]agent.RunTempSweep) {
	t.Helper()
	previous := sweepRunTemp
	t.Cleanup(func() { sweepRunTemp = previous })
	sweepRunTemp = func(opts agent.RunTempSweep) ([]agent.RunTempLeftover, int) {
		*calls = append(*calls, opts)
		return []agent.RunTempLeftover{{Path: "/tmp/multica-mcp-p1-1", Bytes: 7, Age: 49 * time.Hour}}, 0
	}
}

func TestManualGCReportsRunTempLeftovers(t *testing.T) {
	var calls []agent.RunTempSweep
	stubRunTempSweep(t, &calls)
	d := newGCTestDaemon(t, http.NewServeMux())
	d.cfg.GCTaskTempLegacyTTL = 72 * time.Hour

	for _, dryRun := range []bool{true, false} {
		calls = nil
		report := d.RunManualGC(context.Background(), ManualGCOptions{DryRun: dryRun})
		if len(calls) != 1 || calls[0] != (agent.RunTempSweep{DryRun: dryRun, LegacyTTL: 72 * time.Hour}) {
			t.Fatalf("dryRun=%v: sweep calls = %+v", dryRun, calls)
		}
		if len(report.Items) != 1 || report.TotalBytesReclaimed != 7 {
			t.Fatalf("dryRun=%v: report = %+v", dryRun, report)
		}
		item := report.Items[0]
		if item.Path != "/tmp/multica-mcp-p1-1" || item.Bytes != 7 || item.AgeSeconds != 49*3600 || !strings.Contains(item.Reason, "49h") {
			t.Fatalf("dryRun=%v: item = %+v", dryRun, item)
		}
	}

	calls = nil
	d.RunManualGC(context.Background(), ManualGCOptions{DryRun: true, ArtifactsOnly: true})
	d.runGC(context.Background())
	if len(calls) != 0 {
		t.Fatalf("artifacts-only and background GC swept temp folders: %+v", calls)
	}
}

// A manual GC must report leftovers even before any workspace exists.
func TestManualGCReportsRunTempLeftoversWithoutWorkspacesRoot(t *testing.T) {
	var calls []agent.RunTempSweep
	stubRunTempSweep(t, &calls)
	d := newGCTestDaemon(t, http.NewServeMux())
	d.cfg.WorkspacesRoot = filepath.Join(t.TempDir(), "missing")
	if report := d.RunManualGC(context.Background(), ManualGCOptions{DryRun: true}); len(report.Items) != 1 {
		t.Fatalf("report = %+v, want one item", report)
	}
}
