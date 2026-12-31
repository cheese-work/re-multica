package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/multica-ai/multica/server/internal/daemonws"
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

func TestDaemonWSHeartbeatStoresHostSampleInAuthorizedWorkspaces(t *testing.T) {
	if testHandler == nil {
		t.Fatal("database required for WebSocket host sample checks")
	}
	daemonID := uuid.NewString()
	machine := "local:" + daemonID
	dbfx.Cleanup(t, "DELETE FROM runtime_host_sample WHERE machine = $1", machine)
	identity := daemonws.ClientIdentity{
		UserID:        testUserID,
		RuntimeLeases: make(map[string]*daemonws.RuntimeLease),
	}
	addRuntime := func(workspaceID, runtimeDaemonID string) string {
		id := dbfx.Runtime(t, "WS host sample", testutil.Cols{
			"workspace_id": workspaceID,
			"runtime_mode": "local",
			"daemon_id":    runtimeDaemonID,
			"provider":     uuid.NewString(),
		})
		lease := daemonws.NewRuntimeLease(workspaceID, "online", time.Now(), true)
		lease.DaemonID = runtimeDaemonID
		identity.WorkspaceIDs = append(identity.WorkspaceIDs, workspaceID)
		identity.RuntimeLeases[id] = lease
		identity.RuntimeIDs = append(identity.RuntimeIDs, id)
		return id
	}
	newWorkspace := func() string {
		return dbfx.Insert(t, "workspace", testutil.Cols{
			"name":         "WS host sample",
			"slug":         "ws-host-" + uuid.NewString(),
			"issue_prefix": "WHS",
		})
	}

	first := addRuntime(testWorkspaceID, daemonID)
	secondWorkspace := newWorkspace()
	addRuntime(secondWorkspace, daemonID)
	revokedWorkspace := newWorkspace()
	revoked := addRuntime(revokedWorkspace, daemonID)
	identity.RuntimeLeases[revoked].MarkMembershipVerified(time.Now().Add(-2 * daemonWSMembershipRecheckInterval))
	inactiveWorkspace := newWorkspace()
	inactive := addRuntime(inactiveWorkspace, daemonID)
	otherDaemon := uuid.NewString()
	otherWorkspace := newWorkspace()
	addRuntime(otherWorkspace, otherDaemon)
	dbfx.Cleanup(t, "DELETE FROM runtime_host_sample WHERE machine = $1", "local:"+otherDaemon)

	hub := daemonws.NewHub()
	hub.SetHeartbeatHandler(testHandler.HandleDaemonWSHeartbeat)
	registered := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.HandleWebSocket(w, r, identity)
		close(registered)
	}))
	defer server.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial daemon WebSocket: %v", err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	readAck := func(runtimeID string) protocol.DaemonHeartbeatAckPayload {
		t.Helper()
		var frame protocol.Message
		var ack protocol.DaemonHeartbeatAckPayload
		if err := conn.ReadJSON(&frame); err != nil {
			t.Fatalf("read heartbeat ack: %v", err)
		}
		if err := json.Unmarshal(frame.Payload, &ack); err != nil ||
			frame.Type != protocol.EventDaemonHeartbeatAck || ack.RuntimeID != runtimeID {
			t.Fatalf("unexpected heartbeat ack: frame = %+v, ack = %+v, error = %v", frame, ack, err)
		}
		return ack
	}
	select {
	case <-registered:
	case <-time.After(5 * time.Second):
		t.Fatal("daemon WebSocket was not registered")
	}
	hub.NotifyRuntimeGone(inactive)
	if ack := readAck(inactive); !ack.RuntimeGone {
		t.Fatalf("expected invalidation ack for inactive runtime, got %+v", ack)
	}
	payload, err := json.Marshal(protocol.DaemonHeartbeatRequestPayload{
		RuntimeID: first, Resources: protocol.Resources{protocol.HostCPUPercent: 71},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteJSON(protocol.Message{Type: protocol.EventDaemonHeartbeat, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if ack := readAck(first); ack.RuntimeGone {
		t.Fatalf("sending runtime was rejected: %+v", ack)
	}
	for _, tc := range []struct {
		name, workspace, machine string
		want                     int
	}{
		{"sending workspace", testWorkspaceID, machine, 1},
		{"second authorized workspace", secondWorkspace, machine, 1},
		{"revoked membership", revokedWorkspace, machine, 0},
		{"inactive runtime", inactiveWorkspace, machine, 0},
		{"different daemon", otherWorkspace, "local:" + otherDaemon, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var count int
			err := testHandler.DB.QueryRow(t.Context(), `SELECT count(*) FROM runtime_host_sample
				WHERE workspace_id = $1 AND machine = $2 AND coarse AND gauges @> '{"host_cpu_percent":71}'`,
				tc.workspace, tc.machine).Scan(&count)
			if err != nil || count != tc.want {
				t.Fatalf("host sample rows = %d, want %d (error %v)", count, tc.want, err)
			}
		})
	}
}
