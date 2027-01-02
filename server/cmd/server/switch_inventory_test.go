package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestSwitchInventoryOnRESTRouter(t *testing.T) {
	t.Setenv("MULTICA_EMAIL_OPERATOR_WORKSPACE_ID", testWorkspaceID)
	t.Setenv("MULTICA_CONFIG_WRITE_MODE", "log")
	const recipient = "recipient-fixture"
	t.Setenv(questionTimingShadowRecipient, recipient)
	router := NewRouter(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil)
	path := "/api/workspaces/" + testWorkspaceID + "/switches"
	call := func(token string) *testutil.Response {
		req := testutil.JSONRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		return testutil.Call(t, router.ServeHTTP, req)
	}
	pat, err := auth.GeneratePATToken()
	if err != nil {
		t.Fatal(err)
	}
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	f.Insert(t, "personal_access_token", testutil.Cols{
		"user_id": testUserID, "name": "Switch inventory fixture",
		"token_hash": auth.HashToken(pat), "token_prefix": pat[:12],
	})
	call(pat).Want(http.StatusForbidden)
	response := call(testToken).Want(http.StatusOK)
	var list featureflags.SwitchList
	response.JSON(&list)
	if strings.Contains(response.Body.String(), recipient) || list.ServerRows != "visible" {
		t.Fatal("unsafe or incomplete operator response")
	}
	states := make(map[string]featureflags.State)
	for _, row := range list.Rows {
		states[row.Key] = row.State
	}
	if states["MULTICA_CONFIG_WRITE_MODE"] != featureflags.LogOnly ||
		states[questionTimingShadowRecipient] != featureflags.Set {
		t.Fatalf("unexpected live state projection: %v", states)
	}
}
