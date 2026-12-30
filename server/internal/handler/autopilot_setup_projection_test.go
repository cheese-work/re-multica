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
			testutil.Call(t, testHandler.GetAutopilot, request("GET", detail, nil, tc.restricted)).
				Want(http.StatusOK).JSON(&response)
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
