package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestHostMetricsReaderRejectsUnauthorizedCredentials(t *testing.T) {
	const route = "/api/runtimes/host-metrics"
	for _, suffix := range []string{"", "?machine=local%3Afixture&range=1h", "?machine=local%3Afixture&range=24h", "?machine=local%3Afixture&range=7d"} {
		t.Run(suffix, func(t *testing.T) {
			req := newRequest(http.MethodGet, route+suffix, nil)
			req.Header.Set("X-Actor-Source", "task_token")
			testutil.Call(t, (&Handler{}).GetHostMetrics, req).Want(http.StatusForbidden)
			if testHandler == nil {
				t.Fatal("database required for member and owner checks")
			}
			member := createPlainMember(t, uuid.NewString()+"@example.test")
			req = newRequestAs(member, http.MethodGet, route+suffix, nil)
			req = req.WithContext(middleware.WithLoginSession(req.Context()))
			testutil.Call(t, testHandler.GetHostMetrics, req).Want(http.StatusForbidden)
			req = newRequest(http.MethodGet, route+suffix, nil)
			req = req.WithContext(middleware.WithLoginSession(req.Context()))
			testutil.Call(t, testHandler.GetHostMetrics, req).Want(http.StatusOK)
		})
	}
}

func TestHostMetricsCoalesceMachineAndKeepWorkspaceScope(t *testing.T) {
	host := strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
	machine := "host:" + host
	dbfx.Cleanup(t, "DELETE FROM runtime_host_sample WHERE machine = $1", machine)
	first := dbfx.Runtime(t, "Host A", testutil.Cols{
		"runtime_mode": "local", "daemon_id": uuid.NewString(), "metadata": map[string]string{"host_id": host},
	})
	second := dbfx.Runtime(t, "Host B", testutil.Cols{
		"runtime_mode": "local", "daemon_id": uuid.NewString(), "metadata": map[string]string{"host_id": host},
	})
	testHandler.storeHostMetrics(t.Context(), []string{first, second}, protocol.Resources{
		protocol.HostCPUPercent: 71, "host_disk_total_bytes": 17, "hidden_fixture_gauge": 42069,
	})
	dbfx.Exec(t, `INSERT INTO runtime_host_sample VALUES ($1, $2, true,
		date_trunc('minute', now()), now(), '{"host_cpu_percent":99}')`, uuid.NewString(), machine)

	for _, period := range []string{"1h", "24h", "7d"} {
		req := newRequest(http.MethodGet, "/api/runtimes/host-metrics?range="+period+"&machine="+machine, nil)
		req = req.WithContext(middleware.WithLoginSession(req.Context()))
		res := httptest.NewRecorder()
		testHandler.GetHostMetrics(res, req)
		var points []hostMetricPoint
		if err := json.Unmarshal(res.Body.Bytes(), &points); err != nil || res.Code != http.StatusOK || len(points) != 1 {
			t.Fatalf("%s: status %d, body %s", period, res.Code, res.Body.String())
		}
		var gauges protocol.Resources
		if err := json.Unmarshal(points[0].Gauges, &gauges); err != nil || gauges[protocol.HostCPUPercent] != 71 || len(gauges) != 2 {
			t.Fatalf("%s: unexpected gauges %s", period, points[0].Gauges)
		}
	}
}
