package metrics

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

const testDaemonID = "01a2a636-f271-76d0-a02f-05b9c9890488"

func TestDaemonResourcesExposeLatestKnownValues(t *testing.T) {
	m := NewBusinessMetrics()
	m.RecordDaemonResources(testDaemonID, protocol.Resources{"host_cpus": 4, "host_load1": 1})
	m.RecordDaemonResources(testDaemonID, protocol.Resources{
		"host_cpus": 8, "host_disk_free_bytes": 0, "host_cpu_busy_seconds_total": 5, "host_swap_used_bytes": -1, "/home/alice": 7,
	})
	want := strings.ReplaceAll(`
# HELP multica_daemon_host_cpu_busy_seconds_total CPU seconds the host spent busy, over all CPUs (Linux only).
# TYPE multica_daemon_host_cpu_busy_seconds_total counter
multica_daemon_host_cpu_busy_seconds_total{daemon="ID"} 5
# HELP multica_daemon_host_cpus Logical CPUs of the host.
# TYPE multica_daemon_host_cpus gauge
multica_daemon_host_cpus{daemon="ID"} 8
# HELP multica_daemon_host_disk_free_bytes Free bytes on the volume that holds the workspaces root.
# TYPE multica_daemon_host_disk_free_bytes gauge
multica_daemon_host_disk_free_bytes{daemon="ID"} 0
`, "ID", testDaemonID)
	if err := testutil.CollectAndCompare(&m.daemonResources, strings.NewReader(want)); err != nil {
		t.Fatal(err)
	}
}

func TestDaemonResourcesDropSilentDaemonsAndBoundTheirNumber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewBusinessMetrics()
		one := protocol.Resources{"host_cpus": 1}
		for range 505 {
			m.RecordDaemonResources(uuid.NewString(), one)
		}
		if n := testutil.CollectAndCount(&m.daemonResources); n != 500 {
			t.Fatalf("daemons = %d, want 500", n)
		}
		time.Sleep(10*time.Minute + time.Second)
		if n := testutil.CollectAndCount(&m.daemonResources); n != 0 {
			t.Fatalf("silent daemons still shown = %d", n)
		}
		m.RecordDaemonResources(testDaemonID, one)
		if n := testutil.CollectAndCount(&m.daemonResources); n != 1 {
			t.Fatalf("new daemon after the old ones expired = %d, want 1", n)
		}
	})
}

func TestDaemonResourcesIgnoreHostnamesAndEmptySamples(t *testing.T) {
	var disabled *BusinessMetrics
	disabled.RecordDaemonResources(testDaemonID, protocol.Resources{"host_cpus": 1})
	m := NewBusinessMetrics()
	m.RecordDaemonResources("Alices-MacBook.local", protocol.Resources{"host_cpus": 1})
	m.RecordDaemonResources("", protocol.Resources{"host_cpus": 1})
	m.RecordDaemonResources(testDaemonID, nil)
	if n := testutil.CollectAndCount(&m.daemonResources); n != 0 {
		t.Fatalf("series = %d, want 0", n)
	}
}
