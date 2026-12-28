package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/realtime"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// Exercise actual task-token authentication and both registered setup routes.
// Both humans are owners, so role capping cannot hide a missing self gate.
// Another owner triggered the run on this runtime owner's agent.
func TestWorkspaceSetupRoutesRequireSelf(t *testing.T) {
	f := dbfx.New(testPool, testWorkspaceID, testUserID)
	f.WorkspaceID = f.Workspace(t, "Setup actor gate", "setup-actor-"+uuid.NewString())
	f.Member(t, f.WorkspaceID, f.UserID, "owner")
	other := f.User(t, "Setup member", uuid.NewString()+"@example.test")
	f.Member(t, f.WorkspaceID, other, "owner")
	runtime := f.Runtime(t, "Setup owner runtime")
	agent := f.Agent(t, "Setup owner agent", runtime)
	task := f.Task(t, agent, dbfx.Cols{"runtime_id": runtime, "status": "running", "originator_user_id": other, "accountable_user_id": other})
	token := mintInboxTaskToken(t, f, task, agent)
	pat, err := auth.GeneratePATToken()
	if err != nil {
		t.Fatal(err)
	}
	f.Insert(t, "personal_access_token", dbfx.Cols{"user_id": f.UserID, "name": "setup owner control", "token_hash": auth.HashToken(pat), "token_prefix": pat[:12]})
	flags := featureflag.NewStaticProvider()
	flags.Set(featureflags.WorkspaceOnboarding, featureflag.Rule{Default: true})
	router, _ := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{FeatureFlags: featureflag.NewService(flags)})
	base := "/api/workspaces/" + f.WorkspaceID
	call := func(method, path, bearer, body, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+bearer)
		r.Header.Set("X-Workspace-ID", f.WorkspaceID)
		r.Header.Set("X-Actor-Source", "member")
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	plan := func() string {
		choice := `{"target":{"name":"Replica","slug":"replica-` + uuid.NewString() + `","issue_prefix":"RP"},"selections":[],"overrides":{}}`
		w := call("POST", base+"/setup-plans", pat, choice, "")
		if w.Code != 200 {
			t.Fatalf("owner plan: %d %s", w.Code, w.Body.String())
		}
		var p map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(map[string]json.RawMessage{"choice": p["choice"], "revision": p["revision"], "expires_at": p["expires_at"]})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// Valid owner controls establish that neither route fails on a fixture lookup.
	w := call("POST", base+"/setups", pat, plan(), uuid.NewString())
	if w.Code != 200 {
		t.Fatalf("owner start: %d %s", w.Code, w.Body.String())
	}
	var receipt struct {
		ID string `json:"setup_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.ID == "" {
		t.Fatal("missing setup ID")
	}
	statusPath := base + "/setups/" + receipt.ID
	if w := call("GET", statusPath, pat, "", ""); w.Code != 200 {
		t.Fatalf("owner status: %d %s", w.Code, w.Body.String())
	}
	deniedBody := plan()
	for _, tc := range []struct{ method, path, body string }{{"POST", base + "/setups", deniedBody}, {"GET", statusPath, ""}} {
		t.Run(tc.method, func(t *testing.T) {
			w := call(tc.method, tc.path, token, tc.body, uuid.NewString())
			if w.Code != 403 {
				t.Errorf("other-triggered task token: got %d, want 403: %s", w.Code, w.Body.String())
			}
		})
	}
	if n := f.Count(t, `SELECT count(*) FROM workspace_setup WHERE workspace_id=$1`, f.WorkspaceID); n != 1 {
		t.Errorf("denied start wrote a ledger row: got %d, want 1 owner receipt", n)
	}
}
