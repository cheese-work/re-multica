package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestSquadInstructionsProjection(t *testing.T) {
	const instructions = "Check the release checklist."

	bus := events.New()
	h := &Handler{Queries: testHandler.Queries, TxStarter: testPool, Bus: bus}
	var deliveries []events.Event
	bus.SubscribeAll(func(e events.Event) { deliveries = append(deliveries, e) })
	leader := createHandlerTestAgent(t, "squad-projection-leader", nil)
	workspace := middleware.RequireWorkspaceMember(h.Queries)

	routed := func(handler http.HandlerFunc, limited bool) http.HandlerFunc {
		return workspace(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if limited {
				// Exercise write and read permissions independently while
				// custom role assignment is gated.
				member, _ := ctxMember(r.Context())
				member.Role = "test-no-instructions-read"
				r = r.WithContext(middleware.SetMemberContext(r.Context(), testWorkspaceID, member))
			}
			handler(w, r)
		})).ServeHTTP
	}
	request := func(method, path, squadID string, body any) *http.Request {
		req := newRequestAsUser(testUserID, method, path, body)
		if squadID != "" {
			req = withURLParam(req, "id", squadID)
		}
		return req
	}

	var created SquadResponse
	testutil.Call(t, routed(h.CreateSquad, false), request("POST", "/api/squads", "", map[string]string{
		"name": "Projection Squad", "leader_id": leader, "instructions": instructions,
	})).Want(http.StatusCreated).JSON(&created)
	t.Cleanup(func() {
		dbfx.Exec(t, "DELETE FROM squad_member WHERE squad_id = $1", created.ID)
		dbfx.Exec(t, testutil.DeleteSquadByID, created.ID)
	})
	if created.Instructions != instructions || created.InstructionsRedacted {
		t.Fatal("authorized create should return instructions")
	}

	path := "/api/squads/" + created.ID
	for _, viewer := range []struct {
		name    string
		limited bool
		want    string
	}{
		{name: "authorized", want: instructions},
		{name: "limited", limited: true},
	} {
		t.Run(viewer.name, func(t *testing.T) {
			t.Run("detail", func(t *testing.T) {
				var resp SquadResponse
				testutil.Call(t, routed(h.GetSquad, viewer.limited), request("GET", path, created.ID, nil)).
					Want(http.StatusOK).JSON(&resp)
				if resp.ID != created.ID || resp.MemberCount != 1 || resp.Instructions != viewer.want || resp.InstructionsRedacted != viewer.limited {
					t.Fatalf("unexpected detail projection: %+v", resp)
				}
			})
			t.Run("list", func(t *testing.T) {
				var squads []SquadResponse
				testutil.Call(t, routed(h.ListSquads, viewer.limited), request("GET", "/api/squads", "", nil)).
					Want(http.StatusOK).JSON(&squads)
				for _, squad := range squads {
					if squad.ID == created.ID {
						if squad.MemberCount != 1 || squad.Instructions != viewer.want || squad.InstructionsRedacted != viewer.limited {
							t.Fatalf("unexpected list projection: %+v", squad)
						}
						return
					}
				}
				t.Fatal("squad missing from list")
			})
			t.Run("briefs", func(t *testing.T) {
				var resp SquadBriefsResponse
				testutil.Call(t, routed(h.ListSquadBriefs, viewer.limited), request("GET", path+"/briefs", created.ID, nil)).
					Want(http.StatusOK).JSON(&resp)
				if len(resp.Briefs) != 1 || strings.Contains(resp.Briefs[0].Brief, instructions) != !viewer.limited {
					t.Fatal("brief projection does not match the caller's instructions read permission")
				}
			})
		})
	}

	t.Run("write responses", func(t *testing.T) {
		testutil.Call(t, routed(h.UpdateSquad, true), request("PUT", path, created.ID, map[string]string{
			"name": "Not saved", "instructions": "",
		})).Want(http.StatusForbidden)
		var updated SquadResponse
		testutil.Call(t, routed(h.GetSquad, false), request("GET", path, created.ID, nil)).
			Want(http.StatusOK).JSON(&updated)
		if updated.Name != created.Name || updated.Instructions != instructions {
			t.Fatalf("refused write changed the squad: %+v", updated)
		}
		testutil.Call(t, routed(h.UpdateSquad, true), request("PUT", path, created.ID, map[string]string{"name": "Renamed"})).
			Want(http.StatusOK).JSON(&updated)
		if updated.Name != "Renamed" || updated.Instructions != "" || !updated.InstructionsRedacted {
			t.Fatalf("limited rename should return the new name with redacted instructions: %+v", updated)
		}
		testutil.Call(t, routed(h.UpdateSquad, false), request("PUT", path, created.ID, map[string]string{"instructions": ""})).
			Want(http.StatusOK).JSON(&updated)
		if updated.Instructions != "" || updated.InstructionsRedacted {
			t.Fatal("authorized edit should be able to explicitly clear instructions")
		}
		testutil.Call(t, routed(h.GetSquad, true), request("GET", path, created.ID, nil)).
			Want(http.StatusOK).JSON(&updated)
		if updated.Instructions != "" || !updated.InstructionsRedacted {
			t.Fatal("limited readers should see redaction even when the stored instructions are empty")
		}
		var limited SquadResponse
		testutil.Call(t, routed(h.CreateSquad, true), request("POST", "/api/squads", "", map[string]string{
			"name": "Limited Projection Squad", "leader_id": leader, "instructions": instructions,
		})).Want(http.StatusCreated).JSON(&limited)
		t.Cleanup(func() {
			dbfx.Exec(t, "DELETE FROM squad_member WHERE squad_id = $1", limited.ID)
			dbfx.Exec(t, testutil.DeleteSquadByID, limited.ID)
		})
		if limited.ID == "" || limited.Instructions != "" || !limited.InstructionsRedacted {
			t.Error("limited create should return the squad with empty instructions")
		}
	})

	t.Run("events", func(t *testing.T) {
		if len(deliveries) != 4 || deliveries[0].Type != protocol.EventSquadCreated || deliveries[1].Type != protocol.EventSquadUpdated {
			t.Fatalf("unexpected squad events: %+v", deliveries)
		}
		for _, ev := range deliveries {
			payload, ok := ev.Payload.(map[string]any)
			squad, hasSquad := payload["squad"].(SquadResponse)
			if !ok || !hasSquad || squad.ID == "" || squad.Instructions != "" || !squad.InstructionsRedacted {
				t.Errorf("%s must include a squad summary with empty instructions", ev.Type)
			}
		}
	})
}
