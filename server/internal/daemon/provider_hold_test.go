package daemon

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestProviderHoldHeartbeats(t *testing.T) {
	var single protocol.DaemonHeartbeatRequestPayload
	var batch protocol.DaemonHeartbeatBatchRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		single = protocol.DaemonHeartbeatRequestPayload{}
		batch = protocol.DaemonHeartbeatBatchRequest{}
		if err := json.Unmarshal(body, &single); err != nil {
			t.Error(err)
		}
		if err := json.Unmarshal(body, &batch); err != nil {
			t.Error(err)
		}
		w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()
	d := New(Config{ServerBaseURL: srv.URL, WorkspacesRoot: t.TempDir()}, slog.Default())
	d.runtimeIndex = map[string]Runtime{
		"held": {Provider: "codex"}, "shared": {Provider: "codex"},
		"other-profile": {Provider: "codex", ProfileID: "separate"}, "other-provider": {Provider: "claude"},
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	for range breakerThreshold {
		d.breaker.failed("codex/", "failure", "no answer", now, time.Time{})
	}
	d.breaker.admit("codex/", "probe")
	d.breaker.failed("codex/", "probe", "no answer", now.Add(time.Minute), time.Time{})
	check := func(id string, since *time.Time, held bool) {
		t.Helper()
		if held && (since == nil || !since.Equal(now)) {
			t.Fatalf("%s: hold = %v, want %s", id, since, now)
		}
		if !held && since != nil {
			t.Fatalf("%s: unexpected hold %v", id, since)
		}
	}
	ids := []string{"held", "shared", "other-profile", "other-provider"}
	for _, id := range ids {
		if _, err := d.client.SendHeartbeat(t.Context(), id, ""); err != nil {
			t.Fatal(err)
		}
		check(id, single.ProviderHold.Since, id == "held" || id == "shared")
	}
	if _, err := d.client.SendHeartbeatBatch(t.Context(), ids, ""); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		report, ok := batch.ProviderHolds[id]
		if !ok {
			t.Fatalf("no report for %s", id)
		}
		since := report.Since
		check(id, since, id == "held" || id == "shared")
	}
	writes := make(chan *wsOutbound, len(ids))
	d.sendWSHeartbeats(t.Context(), ids, writes)
	for _, id := range ids {
		var msg protocol.Message
		if err := json.Unmarshal((<-writes).data, &msg); err != nil {
			t.Fatal(err)
		}
		var beat protocol.DaemonHeartbeatRequestPayload
		if err := json.Unmarshal(msg.Payload, &beat); err != nil {
			t.Fatal(err)
		}
		check(id, beat.ProviderHold.Since, id == "held" || id == "shared")
	}
	d.breaker.admit("codex/", "recovery")
	d.breaker.answered("recovery")
	check("recovered", d.providerHoldSince("held"), false)
	if _, err := d.client.SendHeartbeat(t.Context(), "held", ""); err != nil {
		t.Fatal(err)
	}
	check("recovered HTTP", single.ProviderHold.Since, false)
	d.breaker.failed("codex/", "failure", "no answer", now.Add(2*time.Minute), time.Time{})
	if since := d.providerHoldSince("held"); since == nil || !since.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("reopened hold = %v", since)
	}
}
