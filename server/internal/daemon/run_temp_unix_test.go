//go:build linux || darwin

package daemon

import (
	"testing"

	"github.com/multica-ai/multica/server/pkg/agent"
)

func TestDaemonStartSweepsRunTemp(t *testing.T) {
	var calls []agent.RunTempSweep
	stubRunTempSweep(t, &calls)
	f := newCrashFixture(t, "sleep 600")
	f.start(t, "crash")
	if len(calls) != 1 || calls[0] != (agent.RunTempSweep{Startup: true}) {
		t.Fatalf("sweep calls at daemon start = %+v, want one startup sweep", calls)
	}
}
