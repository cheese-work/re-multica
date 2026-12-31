package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

type daemonSlotsView struct {
	DaemonSlots *DaemonSlots `json:"daemon_slots"`
}

func TestRuntimeDaemonSlots(t *testing.T) {
	for _, backend := range []string{"memory", "redis"} {
		t.Run(backend, func(t *testing.T) {
			h := *testHandler
			h.Restarts = NewRestartStore(nil)
			if backend == "redis" {
				rdb := newRedisTestClient(t)
				h.Restarts = NewRestartStore(rdb)
				stores := newRedisHeartbeatHandler(rdb, &recordingHeartbeatScheduler{})
				h.LivenessStore, h.UpdateStore = stores.LivenessStore, stores.UpdateStore
				h.ModelListStore, h.LocalSkillListStore = stores.ModelListStore, stores.LocalSkillListStore
				h.LocalSkillImportStore, h.HeartbeatScheduler = stores.LocalSkillImportStore, stores.HeartbeatScheduler
			}
			hints := &runtimeLocalSkillPendingWorkRecorder{}
			h.DaemonPendingWork = hints
			id, owner, other := runtimeVisibilityFixture(t)
			if _, err := testPool.Exec(t.Context(), `UPDATE agent_runtime SET visibility='public', daemon_id=$1, runtime_mode='local', metadata='{}' WHERE id=$2`, randomID(), id); err != nil {
				t.Fatal(err)
			}

			do := func(handler http.HandlerFunc, user, method, actor string, body any, want int) []byte {
				t.Helper()
				r := withURLParams(newRequestAs(user, method, "/api/runtimes/"+id, body), "runtimeId", id)
				if actor != "" {
					r.Header.Set("X-Actor-Source", actor)
				}
				w := httptest.NewRecorder()
				handler(w, r)
				if w.Code != want {
					t.Fatalf("%s %v as %q: got %d want %d: %s", method, body, actor, w.Code, want, w.Body.String())
				}
				return w.Body.Bytes()
			}
			patch := func(user, actor string, body map[string]any, want int) daemonSlotsView {
				t.Helper()
				var view daemonSlotsView
				raw := do(h.UpdateAgentRuntime, user, http.MethodPatch, actor, body, want)
				if want == http.StatusOK {
					if err := json.Unmarshal(raw, &view); err != nil {
						t.Fatal(err)
					}
				}
				return view
			}
			set := func(n int) map[string]any { return map[string]any{"daemon_max_concurrent_tasks": n} }
			listed := func(user string) daemonSlotsView {
				t.Helper()
				var views []struct {
					ID string `json:"id"`
					daemonSlotsView
				}
				if err := json.Unmarshal(do(h.ListAgentRuntimes, user, http.MethodGet, "", nil, 200), &views); err != nil {
					t.Fatal(err)
				}
				for _, view := range views {
					if view.ID == id {
						return view.daemonSlotsView
					}
				}
				t.Fatal("runtime missing from list")
				return daemonSlotsView{}
			}
			boot := randomID()
			var pause *protocol.ClaimPause
			instance := func(max int) map[string]any {
				sample := map[string]any{"id": boot, "profile": "work", "pid": 42, "active_tasks": 2, "max_concurrent_tasks": max}
				if pause != nil {
					sample["claim_pause_reported"] = true
					sample["claims_paused_reason"] = *pause
					sample["claims_paused_seconds"] = 120
				}
				return sample
			}
			// beat sends one HTTP heartbeat and returns the offered limit.
			beat := func(max int) int {
				t.Helper()
				var ack struct {
					Pending int `json:"pending_max_concurrent_tasks"`
				}
				raw := do(h.DaemonHeartbeat, owner, http.MethodPost, "", map[string]any{"runtime_id": id, "restart_instance": instance(max)}, 200)
				if err := json.Unmarshal(raw, &ack); err != nil {
					t.Fatal(err)
				}
				return ack.Pending
			}

			patch(owner, "", set(24), http.StatusConflict) // no live daemon
			beat(0)                                        // a daemon that predates live resizing
			patch(owner, "", set(24), http.StatusConflict)
			if listed(owner).DaemonSlots != nil {
				t.Fatal("listed slots the daemon never reported")
			}

			beat(10)
			slots := listed(owner).DaemonSlots
			if slots == nil || slots.Max != 10 || slots.Active != 2 || slots.PendingMax != 0 {
				t.Fatalf("listed slots = %+v, want 2 of 10", slots)
			}

			if slots.ClaimPauseReported {
				t.Fatal("legacy daemon unexpectedly reported claiming status")
			}
			lowDisk := protocol.LowDisk
			pause = &lowDisk
			start := time.Now().Add(-2 * time.Minute)
			beat(10)
			public := listed(other).DaemonSlots
			if public == nil || public.Reason != lowDisk || !public.ClaimPauseReported || public.PausedSince == nil ||
				public.PausedSince.Before(start.Add(-time.Second)) || public.PausedSince.After(time.Now().Add(-2*time.Minute)) {
				t.Fatalf("unexpected pause report for a workspace member: %+v", public)
			}
			lowDisk = ""
			beat(10)
			if resumed := listed(other).DaemonSlots; resumed == nil || !resumed.ClaimPauseReported || resumed.Reason != "" || resumed.PausedSince != nil {
				t.Fatalf("did not clear pause after heartbeat: %+v", resumed)
			}

			patch(other, "", set(24), http.StatusForbidden)
			for _, actor := range []string{"task_token", "mcp"} {
				patch(owner, actor, set(24), http.StatusForbidden)
			}
			for _, n := range []int{-1, 0, 101} {
				patch(owner, "", set(n), http.StatusBadRequest)
			}
			// A rejected daemon limit must not leave other fields applied.
			patch(owner, "", map[string]any{"daemon_max_concurrent_tasks": 101, "custom_name": "half applied"}, http.StatusBadRequest)
			var name *string
			if err := testPool.QueryRow(t.Context(), `SELECT custom_name FROM agent_runtime WHERE id=$1`, id).Scan(&name); err != nil || name != nil {
				t.Fatalf("custom_name = %v (%v), want untouched", name, err)
			}
			if got := beat(10); got != 0 {
				t.Fatalf("rejected requests queued a change to %d", got)
			}

			view := patch(owner, "", set(24), http.StatusOK)
			if view.DaemonSlots == nil || view.DaemonSlots.Max != 10 || view.DaemonSlots.PendingMax != 24 {
				t.Fatalf("patch response slots = %+v", view.DaemonSlots)
			}
			if want := id + ":" + "daemon_config"; !slices.Contains(hints.hints, want) {
				t.Fatalf("hints = %v, want %s", hints.hints, want)
			}
			for range 2 { // re-offered until the daemon reports it
				if got := beat(10); got != 24 {
					t.Fatalf("offered limit = %d, want 24", got)
				}
			}

			ws, ok := h.buildDaemonWebSocketIdentity(httptest.NewRecorder(), newRequestAs(owner, "GET", "/", nil), []string{id}, owner)
			if !ok {
				t.Fatal("no websocket identity")
			}
			var payload protocol.DaemonHeartbeatRequestPayload
			raw, _ := json.Marshal(map[string]any{"runtime_id": id, "restart_instance": instance(10)})
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatal(err)
			}
			ack, err := h.HandleDaemonWSHeartbeat(t.Context(), ws, id, payload)
			if err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(ack)
			var wsAck struct {
				Pending int `json:"pending_max_concurrent_tasks"`
			}
			if err := json.Unmarshal(encoded, &wsAck); err != nil || wsAck.Pending != 24 {
				t.Fatalf("ws ack %s (%v), want pending 24", encoded, err)
			}

			if got := beat(24); got != 0 {
				t.Fatalf("still offering %d after the daemon applied it", got)
			}
			if got := beat(10); got != 0 {
				t.Fatalf("an applied change was offered again: %d", got)
			}
			beat(24)
			slots = listed(owner).DaemonSlots
			if slots == nil || slots.Max != 24 || slots.PendingMax != 0 {
				t.Fatalf("listed slots after apply = %+v", slots)
			}

			// The daemon applies an offer before its next heartbeat reports it. A
			// request made in that gap, an undo included, must still reach it.
			for _, next := range []int{40, 24} {
				beat(24)
				patch(owner, "", set(30), http.StatusOK)
				if got := beat(24); got != 30 { // applied from here on
					t.Fatalf("offered limit = %d, want 30", got)
				}
				patch(owner, "", set(next), http.StatusOK)
				if got := beat(30); got != next {
					t.Fatalf("limit asked for before 30 was reported: offered %d, want %d", got, next)
				}
				if got := beat(next); got != 0 {
					t.Fatalf("still offering %d after the daemon applied %d", got, next)
				}
			}
			patch(owner, "", set(30), http.StatusOK)
			patch(owner, "", set(40), http.StatusOK)
			patch(owner, "", set(50), http.StatusOK)
			if got := beat(40); got != 50 {
				t.Fatalf("offered limit = %d, want the latest request 50", got)
			}
			if slots := listed(owner).DaemonSlots; slots == nil || slots.Max != 40 || slots.PendingMax != 50 {
				t.Fatalf("listed slots = %+v, want 40 with 50 pending", slots)
			}
			// Back at a limit it had left: that change came from elsewhere and wins.
			if got := beat(24); got != 0 {
				t.Fatalf("overrode a local change with %d", got)
			}

			// The limit is the machine's, across every workspace its daemon serves,
			// so no workspace role lets anyone but its owner change it.
			for _, role := range []string{"admin", "owner"} {
				setRuntimeTestMemberRole(t, other, role)
				patch(other, "", set(30), http.StatusForbidden)
				if got := beat(24); got != 0 {
					t.Fatalf("a workspace %s queued a change to %d", role, got)
				}
			}
			patch(other, "", map[string]any{"custom_name": "renamed by a workspace owner"}, http.StatusOK)

			// Two live daemons under one identity: neither can be targeted.
			do(h.DaemonHeartbeat, owner, http.MethodPost, "", map[string]any{"runtime_id": id}, 200)
			beat(24)
			patch(owner, "", set(40), http.StatusConflict)

			if _, err := testPool.Exec(t.Context(), `UPDATE agent_runtime SET status='offline' WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
			patch(owner, "", set(40), http.StatusConflict)
		})
	}
}
