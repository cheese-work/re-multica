package handler

import (
	"net/http"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestAutopilotSetupProjection(t *testing.T) {
	fx := newActingFixture(t, "setup projection")
	const prompt = "Fixture autopilot instructions"
	dbfx.Exec(t, "UPDATE autopilot SET description = $1 WHERE id = $2", prompt, fx.autopilotID)
	caller := actingCaller{authUserID: fx.orderingHuman}
	list := "/api/autopilots?workspace_id=" + testWorkspaceID
	detail := "/api/autopilots/" + fx.autopilotID + "?workspace_id=" + testWorkspaceID

	request := func(method, path string, body any, restricted bool) *http.Request {
		r := withURLParams(caller.request(method, path, body), "id", fx.autopilotID)
		if !restricted {
			return r
		}
		r = withMemberEvalCtx(t, r, caller.authUserID)
		member, _ := ctxMember(r.Context())
		member.Role = "test-no-autopilot-read"
		return r.WithContext(middleware.SetMemberContext(r.Context(), testWorkspaceID, member))
	}
	assertSetup := func(t *testing.T, ap AutopilotResponse, visible bool) {
		t.Helper()
		if ap.ID != fx.autopilotID || ap.Title == "" {
			t.Fatalf("missing autopilot summary: %+v", ap)
		}
		if visible {
			if ap.Description == nil || *ap.Description != prompt || ap.IssueTitleTemplate == nil || *ap.IssueTitleTemplate == "" {
				t.Fatalf("missing readable setup: %+v", ap)
			}
		} else if ap.Description != nil || ap.IssueTitleTemplate != nil {
			t.Fatalf("unexpected setup fields: %+v", ap)
		}
	}
	for _, tc := range []struct {
		name       string
		restricted bool
	}{{"full setup", false}, {"summary", true}} {
		t.Run(tc.name, func(t *testing.T) {
			var response struct {
				Autopilot AutopilotResponse `json:"autopilot"`
			}
			result := testutil.Call(t, testHandler.GetAutopilot, request("GET", detail, nil, tc.restricted)).
				Want(http.StatusOK)
			result.JSON(&response)
			var marker struct {
				Autopilot struct {
					SetupRedacted bool `json:"setup_redacted"`
				} `json:"autopilot"`
			}
			result.JSON(&marker)
			if marker.Autopilot.SetupRedacted != tc.restricted {
				t.Fatalf("setup_redacted = %v, want %v", marker.Autopilot.SetupRedacted, tc.restricted)
			}
			assertSetup(t, response.Autopilot, !tc.restricted)

			var rows struct {
				Autopilots []AutopilotResponse `json:"autopilots"`
			}
			testutil.Call(t, testHandler.ListAutopilots, request("GET", list, nil, tc.restricted)).
				Want(http.StatusOK).JSON(&rows)
			for _, ap := range rows.Autopilots {
				if ap.ID == fx.autopilotID {
					assertSetup(t, ap, !tc.restricted)
					return
				}
			}
			t.Fatal("autopilot missing from list")
		})
	}

	for _, field := range []string{"description", "issue_title_template"} {
		t.Run("cannot clear "+field, func(t *testing.T) {
			testutil.Call(t, testHandler.UpdateAutopilot, request("PATCH", detail, map[string]any{field: nil}, true)).
				Want(http.StatusForbidden)
		})
	}

	var mu sync.Mutex
	var updatedEvent AutopilotResponse
	testHandler.Bus.Subscribe(protocol.EventAutopilotUpdated, func(e events.Event) {
		payload, _ := e.Payload.(map[string]any)
		ap, _ := payload["autopilot"].(AutopilotResponse)
		if ap.ID == fx.autopilotID {
			mu.Lock()
			updatedEvent = ap
			mu.Unlock()
		}
	})
	var restrictedUpdate AutopilotResponse
	testutil.Call(t, testHandler.UpdateAutopilot, request("PATCH", detail, map[string]any{"title": "Renamed autopilot"}, true)).
		Want(http.StatusOK).JSON(&restrictedUpdate)
	assertSetup(t, restrictedUpdate, false)
	var authorizedUpdate AutopilotResponse
	testutil.Call(t, testHandler.UpdateAutopilot, request("PATCH", detail, map[string]any{"title": "Renamed by owner"}, false)).
		Want(http.StatusOK).JSON(&authorizedUpdate)
	assertSetup(t, authorizedUpdate, true)

	mu.Lock()
	defer mu.Unlock()
	assertSetup(t, updatedEvent, false)
}

func TestAutopilotRunContentProjection(t *testing.T) {
	fx := newActingFixture(t, "run content")
	runID := dbfx.Insert(t, "autopilot_run", testutil.Cols{
		"autopilot_id": fx.autopilotID, "source": "webhook", "status": "completed",
		"trigger_payload": `{"input":"fixture"}`, "result": `{"output":"fixture"}`,
	})
	deliveryID := dbfx.Insert(t, "webhook_delivery", testutil.Cols{
		"workspace_id": testWorkspaceID, "autopilot_id": fx.autopilotID,
		"trigger_id": fx.webhookTriggerID, "autopilot_run_id": runID, "provider": "generic",
		"raw_body": []byte(`{"input":"fixture"}`), "response_body": "fixture response",
		"reason_code": "payload_filtered",
		"error":       `{"condition":{"path":"input"},"actual_values":["fixture"]}`,
	})
	base := "/api/autopilots/" + fx.autopilotID
	caller := actingCaller{authUserID: fx.orderingHuman}
	for _, tc := range []struct {
		name    string
		canRead bool
	}{{"readable", true}, {"summary only", false}} {
		t.Run(tc.name, func(t *testing.T) {
			req := func(path string) *http.Request {
				r := withURLParams(caller.request("GET", base+path+"?workspace_id="+testWorkspaceID, nil),
					"id", fx.autopilotID, "runId", runID, "deliveryId", deliveryID)
				if tc.canRead {
					return r
				}
				r = withMemberEvalCtx(t, r, caller.authUserID)
				member, _ := ctxMember(r.Context())
				member.Role = "test-no-run-read"
				return r.WithContext(middleware.SetMemberContext(r.Context(), testWorkspaceID, member))
			}

			var run AutopilotRunResponse
			testutil.Call(t, testHandler.GetAutopilotRun, req("/runs/"+runID)).Want(http.StatusOK).JSON(&run)
			if run.ID != runID || (run.TriggerPayload != nil) != tc.canRead || (run.Result != nil) != tc.canRead {
				t.Fatalf("unexpected run detail projection: %+v", run)
			}
			var list struct {
				Runs []AutopilotRunResponse `json:"runs"`
			}
			testutil.Call(t, testHandler.ListAutopilotRuns, req("/runs")).Want(http.StatusOK).JSON(&list)
			if len(list.Runs) != 1 || list.Runs[0].ID != runID || list.Runs[0].TriggerPayload != nil ||
				(list.Runs[0].Result != nil) != tc.canRead {
				t.Fatalf("unexpected run list projection: %+v", list.Runs)
			}
			var delivery WebhookDeliveryResponse
			testutil.Call(t, testHandler.GetAutopilotDelivery, req("/deliveries/"+deliveryID)).Want(http.StatusOK).JSON(&delivery)
			if delivery.ID != deliveryID || (delivery.RawBody != nil) != tc.canRead ||
				(delivery.ResponseBody != nil) != tc.canRead || (delivery.PayloadConditionFailure != nil) != tc.canRead {
				t.Fatalf("unexpected delivery detail projection: %+v", delivery)
			}
			var deliveries struct {
				Deliveries []WebhookDeliveryResponse `json:"deliveries"`
			}
			testutil.Call(t, testHandler.ListAutopilotDeliveries, req("/deliveries")).Want(http.StatusOK).JSON(&deliveries)
			if len(deliveries.Deliveries) != 1 || deliveries.Deliveries[0].ID != deliveryID ||
				(deliveries.Deliveries[0].PayloadConditionFailure != nil) != tc.canRead {
				t.Fatalf("unexpected delivery list projection: %+v", deliveries.Deliveries)
			}
		})
	}
}
