package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemonws"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestProviderHoldHeartbeatStorage(t *testing.T) {
	own := dbfx.Runtime(t, "Held Runtime", testutil.Cols{"owner_id": testUserID, "metadata": `{"unrelated":"keep"}`})
	other := createRuntimeLocalSkillTestRuntime(t, createRuntimeLocalSkillTestMember(t, "member"))
	since := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Microsecond)
	post := func(body map[string]any, status int) {
		t.Helper()
		testutil.Call(t, testHandler.DaemonHeartbeat, newOwnerDaemonRequest(http.MethodPost, "/api/daemon/heartbeat", body)).Want(status)
	}
	want := func(id string, held bool) {
		t.Helper()
		var got *time.Time
		if err := testPool.QueryRow(t.Context(), `SELECT (metadata->>'provider_hold_since')::timestamptz FROM agent_runtime WHERE id=$1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if held && (got == nil || !got.Equal(since)) {
			t.Fatalf("hold = %v, want %s", got, since)
		}
		if !held && got != nil {
			t.Fatalf("hold not cleared: %v", got)
		}
	}
	post(map[string]any{"runtime_id": own, "provider_hold": protocol.ProviderHoldReport{Since: &since}}, http.StatusOK)
	want(own, true)
	post(map[string]any{"runtime_id": own}, http.StatusOK) // old daemon adds no hold query
	want(own, true)
	post(map[string]any{"runtime_id": own, "provider_hold": protocol.ProviderHoldReport{}}, http.StatusOK)
	want(own, false)
	post(map[string]any{"runtime_ids": []string{other, own}, "provider_holds": map[string]protocol.ProviderHoldReport{own: {Since: &since}, other: {Since: &since}}}, http.StatusOK)
	want(own, true)
	want(other, false)
	post(map[string]any{"runtime_ids": []string{own}, "provider_holds": map[string]protocol.ProviderHoldReport{own: {}}}, http.StatusOK)
	want(own, false)
	lease := daemonws.NewRuntimeLease(testWorkspaceID, "online", time.Now(), true)
	identity := daemonws.ClientIdentity{WorkspaceIDs: []string{testWorkspaceID}, RuntimeLeases: map[string]*daemonws.RuntimeLease{own: lease}}
	for _, held := range []bool{true, false} {
		beat := protocol.DaemonHeartbeatRequestPayload{ProviderHold: &protocol.ProviderHoldReport{}}
		if held {
			beat.ProviderHold.Since = &since
		}
		if _, err := testHandler.HandleDaemonWSHeartbeat(t.Context(), identity, own, beat); err != nil {
			t.Fatal(err)
		}
		want(own, held)
	}
	post(map[string]any{"runtime_id": own, "provider_hold": map[string]any{"since": "invalid"}}, http.StatusBadRequest)
	want(own, false)
	var unrelated string
	if err := testPool.QueryRow(t.Context(), `SELECT metadata->>'unrelated' FROM agent_runtime WHERE id=$1`, own).Scan(&unrelated); err != nil || unrelated != "keep" {
		t.Fatalf("unrelated metadata = %q, %v", unrelated, err)
	}
}
