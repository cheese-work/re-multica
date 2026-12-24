package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/multica-ai/multica/server/internal/daemonws"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// Each heartbeat form a sampling daemon uses records the sample under the authorized runtime's
// daemon, and a runtime the caller may not act for records nothing.
func TestDaemonHeartbeatRecordsResources(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	daemonID := uuid.NewString()
	own := dbfx.Runtime(t, "Resources Runtime", testutil.Cols{"daemon_id": daemonID, "owner_id": testUserID})
	other := createRuntimeLocalSkillTestRuntime(t, createRuntimeLocalSkillTestMember(t, "member"))
	sample := protocol.Resources{"host_cpus": 8}
	post := func(body map[string]any, status int) {
		testutil.Call(t, testHandler.DaemonHeartbeat, newOwnerDaemonRequest(http.MethodPost, "/api/daemon/heartbeat", body)).Want(status)
	}

	for _, tc := range []struct {
		name string
		beat func()
		want int
	}{
		{"batch", func() { post(map[string]any{"runtime_ids": []string{other, own}, "resources": sample}, http.StatusOK) }, 1},
		{"websocket", func() {
			lease := daemonws.NewRuntimeLease(testWorkspaceID, "online", time.Now(), true)
			lease.DaemonID = daemonID
			if _, err := testHandler.HandleDaemonWSHeartbeat(t.Context(), daemonws.ClientIdentity{
				WorkspaceIDs:  []string{testWorkspaceID},
				RuntimeLeases: map[string]*daemonws.RuntimeLease{own: lease},
			}, own, protocol.DaemonHeartbeatRequestPayload{Resources: sample}); err != nil {
				t.Fatal(err)
			}
		}, 1},
		{"refused batch", func() { post(map[string]any{"runtime_ids": []string{other}, "resources": sample}, http.StatusOK) }, 0},
		{"no sample", func() { post(map[string]any{"runtime_ids": []string{own}}, http.StatusOK) }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := testHandler.Metrics
			testHandler.Metrics = obsmetrics.NewBusinessMetrics()
			t.Cleanup(func() { testHandler.Metrics = previous })
			tc.beat()
			reg := prometheus.NewRegistry()
			reg.MustRegister(testHandler.Metrics.Collectors()...)
			families, err := reg.Gather()
			if err != nil {
				t.Fatal(err)
			}
			got := 0
			for _, f := range families {
				if f.GetName() != "multica_daemon_host_cpus" {
					continue
				}
				for _, m := range f.GetMetric() {
					got++
					if label := m.GetLabel()[0].GetValue(); label != daemonID {
						t.Errorf("daemon label = %q, want %q", label, daemonID)
					}
				}
			}
			if got != tc.want {
				t.Errorf("daemons recorded = %d, want %d", got, tc.want)
			}
		})
	}
}
