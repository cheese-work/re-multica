package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// The queue may already have moved to a backup when a provider is ready again.
func TestProviderHoldRecoveryWithoutQueuedTasks(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Write([]byte("[]"))
					return
				}
				w.Write([]byte(`{"tasks":[]}`))
			}))
			defer srv.Close()
			d := New(Config{ServerBaseURL: srv.URL, WorkspacesRoot: t.TempDir(), DaemonID: "recovery-test"}, slog.Default())
			d.runtimeIndex["runtime"] = Runtime{ID: "runtime", Provider: provider}
			key := provider + "/"
			var probes atomic.Int32
			if provider == "codex" {
				d.breaker.setTurnProbe(key, func(context.Context) (int64, error) { probes.Add(1); return 1, nil })
			}
			opened := time.Now().Add(-time.Hour)
			for range breakerThreshold {
				d.breaker.failed(key, "old", "no answer", opened, time.Time{})
			}
			if _, err := d.claimUnheld(t.Context(), []string{"runtime"}, 1, nil); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for d.providerHoldSince("runtime") != nil {
				if time.Now().After(deadline) {
					t.Fatal("empty queue prevented the hold from clearing")
				}
				time.Sleep(time.Millisecond)
			}
			if provider == "codex" && probes.Load() != 1 {
				t.Fatalf("provider probes = %d, want 1", probes.Load())
			}
			if provider == "claude" {
				// Opening the server's recovery window must not remove the daemon's
				// one-task probe restriction or conceal another failed probe.
				if n, limited := d.breaker.allowance(key, time.Now()); !limited || n != 1 {
					t.Fatalf("probe allowance = %d, %v", n, limited)
				}
				d.breaker.admit(key, "retry")
				d.breaker.failed(key, "retry", "still failing", time.Now(), time.Time{})
				if d.providerHoldSince("runtime") == nil {
					t.Fatal("failed probe did not block fallback again")
				}
			}
		})
	}
}
