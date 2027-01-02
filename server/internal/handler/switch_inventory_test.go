package handler

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestSwitchInventoryAccess(t *testing.T) {
	operator := dbfx.Workspace(t, "Operator", "operator-"+uuid.NewString())
	workspace := dbfx.Workspace(t, "Workspace", "workspace-"+uuid.NewString())
	owner, _ := newTwoFactorUser(t)
	admin, _ := newTwoFactorUser(t)
	dbfx.Member(t, workspace, owner, "owner")
	dbfx.Member(t, workspace, admin, "admin")
	dbfx.Exec(t, `UPDATE workspace SET settings='{"ask_guard_mode":"warn","delivery_gate":true}' WHERE id=$1`, workspace)
	for _, machine := range []struct{ name, status, report string }{
		{"new", "online", `'{"switches":{"MULTICA_RESOURCE_METRICS":"on"}}'::jsonb`},
		{"old", "online", `'{}'::jsonb`},
		{"offline", "offline", `'{"switches":{"MULTICA_RESOURCE_METRICS":"off"}}'::jsonb`},
	} {
		dbfx.Runtime(t, machine.name, testutil.Cols{
			"workspace_id": workspace, "owner_id": owner, "runtime_mode": "local",
			"daemon_id": uuid.NewString(), "status": machine.status, "metadata": testutil.Raw(machine.report),
		})
	}

	h := &Handler{Queries: testHandler.Queries}
	get := (&instanceEmail{h: h, workspace: parseUUID(operator)}).SwitchInventory(nil)

	request := func(userID string, credential middleware.CredentialType) *http.Request {
		req := testutil.WithURLParams(sessionRequest(userID, http.MethodGet, "/", nil), "id", workspace)
		p := middleware.Principal{CredentialType: credential, UserID: userID, Client: auth.SessionClientLogin}
		return req.WithContext(middleware.WithPrincipal(middleware.WithLoginSession(req.Context()), p))
	}
	testutil.Call(t, get, request(owner, middleware.CredentialTaskToken)).Want(http.StatusForbidden)
	testutil.Call(t, get, request(admin, middleware.CredentialSessionBearer)).Want(http.StatusForbidden)
	var list featureflags.SwitchList
	testutil.Call(t, get, request(owner, middleware.CredentialSessionBearer)).Want(http.StatusOK).JSON(&list)
	if list.ServerRows != "hidden" || len(list.Rows) == 0 {
		t.Fatalf("unexpected response: %+v", list)
	}
	for _, row := range list.Rows {
		if row.Kind == "server" {
			t.Fatalf("server switch escaped operator scope: %s", row.Key)
		}
		switch row.Key {
		case "ask_guard_mode":
			if row.State != featureflags.LogOnly {
				t.Errorf("ask guard: %s", row.State)
			}
		case "delivery_gate":
			if row.State != featureflags.On {
				t.Errorf("delivery gate: %s", row.State)
			}
		case "MULTICA_RESOURCE_METRICS":
			want := []featureflags.MachineState{{Name: "new", State: featureflags.On}, {Name: "old", State: featureflags.Unknown}, {Name: "offline", State: featureflags.Unknown}}
			if row.State != featureflags.Unknown || !slices.Equal(row.Machines, want) {
				t.Errorf("machine reports: %+v", row)
			}
		}
	}

	dbfx.Member(t, operator, owner, "owner")
	testutil.Call(t, get, request(owner, middleware.CredentialSessionBearer)).Want(http.StatusOK).JSON(&list)
	if list.ServerRows != "visible" {
		t.Fatal("server switches hidden from operator owner")
	}
}
