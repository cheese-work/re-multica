package handler

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInspectWorkspaceTemplate_DefaultOff(t *testing.T) {
	req := withURLParam(newRequest(http.MethodGet, "/api/workspaces/"+testWorkspaceID+"/setup-manifest", nil), "id", testWorkspaceID)
	w := httptest.NewRecorder()
	testHandler.InspectWorkspaceTemplate(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("default-off: got %d: %s", w.Code, w.Body.String())
	}
}

func TestInspectWorkspaceTemplate_OwnerManifest(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	req := withURLParam(newRequest(http.MethodGet, "/api/workspaces/"+testWorkspaceID+"/setup-manifest", nil), "id", testWorkspaceID)
	w := httptest.NewRecorder()
	testHandler.InspectWorkspaceTemplate(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("owner manifest: got %d: %s", w.Code, w.Body.String())
	}
}

func inspectTemplate(t *testing.T, user, source string) *httptest.ResponseRecorder {
	t.Helper()
	req := withURLParam(newRequest(http.MethodGet, "/api/workspaces/"+source+"/setup-manifest", nil), "id", source)
	req.Header.Set("X-User-ID", user)
	w := httptest.NewRecorder()
	testHandler.InspectWorkspaceTemplate(w, req)
	return w
}

func TestInspectWorkspaceTemplate_RefusesOtherRolesAndSources(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	for _, role := range []string{"admin", "member", "guest", "outsider"} {
		t.Run(role, func(t *testing.T) {
			user := dbfx.User(t, role, uuid.NewString()+"@example.test")
			if role != "outsider" {
				dbfx.Member(t, testWorkspaceID, user, role)
			}
			w := inspectTemplate(t, user, testWorkspaceID)
			if w.Code != http.StatusForbidden && w.Code != http.StatusNotFound {
				t.Fatalf("role %s got %d: %s", role, w.Code, w.Body.String())
			}
		})
	}
	for _, source := range []string{"invalid", uuid.NewString()} {
		w := inspectTemplate(t, testUserID, source)
		if w.Code != http.StatusBadRequest && w.Code != http.StatusNotFound {
			t.Fatalf("source %s got %d", source, w.Code)
		}
	}
}

func TestInspectWorkspaceTemplate_AllowlistReadOnlyAndPrivateProjects(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	agent := dbfx.Agent(t, "template-agent", testRuntimeID, testutil.Cols{
		"custom_env": `{"KEY":"env-canary"}`, "mcp_config": `{"token":"mcp-canary"}`,
		"custom_args": `["args-canary"]`, "runtime_config": `{"path":"runtime-canary"}`,
	})
	dbfx.Project(t, "hidden-project-canary", testutil.Cols{"visibility": "private"})
	visible := dbfx.Project(t, "visible-project")
	// A read-only transaction makes any accidental write fail at the API boundary.
	tx, err := testPool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(context.Background(), "SET TRANSACTION READ ONLY"); err != nil {
		t.Fatal(err)
	}
	origDB, origQueries := testHandler.DB, testHandler.Queries
	testHandler.DB, testHandler.Queries = tx, origQueries.WithTx(tx)
	defer func() { testHandler.DB, testHandler.Queries = origDB, origQueries }()
	w := inspectTemplate(t, testUserID, testWorkspaceID)
	if w.Code != http.StatusOK {
		t.Fatalf("read-only: %d %s", w.Code, w.Body.String())
	}
	raw := w.Body.String()
	for _, forbidden := range []string{"env-canary", "mcp-canary", "args-canary", "runtime-canary", "hidden-project-canary", handlerTestEmail} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("leaked %s", forbidden)
		}
	}
	for _, included := range []string{agent, visible, "template-agent", "visible-project"} {
		if !strings.Contains(raw, included) {
			t.Fatalf("missing %s: %s", included, raw)
		}
	}
	var manifest struct {
		Items   []struct{ Kind, Action, Reason string }
		Omitted []struct{ Field, Reason string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Omitted) == 0 {
		t.Fatal("missing omitted reasons")
	}
	for _, item := range manifest.Items {
		if item.Action == "" || item.Reason == "" {
			t.Fatalf("missing disposition: %+v", item)
		}
	}
	for _, item := range manifest.Omitted {
		if item.Field == "" || item.Reason == "" {
			t.Fatalf("missing omission: %+v", item)
		}
	}
	// Same input is stable and inspect creates no persisted manifest.
	again := inspectTemplate(t, testUserID, testWorkspaceID)
	if again.Body.String() != raw {
		t.Fatal("repeat inspect changed manifest")
	}
}

func TestInspectWorkspaceTemplate_BoundCredential(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	req := withURLParam(newRequest(http.MethodGet, "/", nil), "id", testWorkspaceID)
	w := httptest.NewRecorder()
	testHandler.InspectWorkspaceTemplate(w, withBoundPAT(req, boundPATWorkspaceID))
	if w.Code != http.StatusNotFound {
		t.Fatalf("bound PAT: %d %s", w.Code, w.Body.String())
	}
}

func TestInspectWorkspaceTemplate_WorkflowProjectionAndHiddenAutopilot(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	project := dbfx.Project(t, "hidden-template-project", testutil.Cols{"visibility": "private"})
	agent := dbfx.Agent(t, "template-autopilot-agent", testRuntimeID)
	dbfx.Insert(t, "autopilot", testutil.Cols{"workspace_id": testWorkspaceID, "title": "hidden-autopilot-canary", "assignee_id": agent, "assignee_type": "agent", "project_id": project, "created_by_type": "member", "created_by_id": testUserID})
	dbfx.Insert(t, "issue_workflow", testutil.Cols{
		"workspace_id": testWorkspaceID, "name": "template-workflow", "initial_status_key": "todo",
		"steps": `[{"status_key":"todo","handler":{"id":"handler-canary"},"instructions":"routing-canary","next_status_key":"done"}]`,
	})
	w := inspectTemplate(t, testUserID, testWorkspaceID)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	for _, forbidden := range []string{"hidden-autopilot-canary", "handler-canary", "routing-canary", "next_status_key"} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Fatalf("leaked %s", forbidden)
		}
	}
	if !strings.Contains(w.Body.String(), `"status_key": "todo"`) && !strings.Contains(w.Body.String(), `"status_key":"todo"`) {
		t.Fatal("missing workflow structure")
	}
}

func TestInspectWorkspaceTemplate_DocReadRights(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	other := dbfx.User(t, "Other doc owner", uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, other, "member")
	seedDoc := func(title, visibility, owner string) string {
		cols := testutil.Cols{
			"workspace_id": testWorkspaceID, "title": title, "visibility": visibility,
			"created_by_type": "member", "created_by_id": other,
			"updated_by_type": "member", "updated_by_id": other,
		}
		if owner != "" {
			cols["owner_id"] = owner
		}
		return dbfx.Insert(t, "doc", cols)
	}
	private := seedDoc("other-private-doc-canary", "private", other)
	shared := seedDoc("shared-doc-control", "workspace", "")
	own := seedDoc("own-private-doc-canary", "private", testUserID)
	w := inspectTemplate(t, testUserID, testWorkspaceID)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	raw := w.Body.String()
	if !strings.Contains(raw, "docs.private") {
		t.Error("missing private-doc omission reason")
	}
	for _, absent := range []string{private, "other-private-doc-canary", own, "own-private-doc-canary"} {
		if strings.Contains(raw, absent) {
			t.Errorf("private doc metadata leaked: %s", absent)
		}
	}
	for _, present := range []string{shared, "shared-doc-control"} {
		if !strings.Contains(raw, present) {
			t.Errorf("shared doc metadata missing: %s", present)
		}
	}
}

func TestInspectWorkspaceTemplate_ExcludesSystemAgents(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	system := dbfx.Agent(t, "system-agent-canary", testRuntimeID, testutil.Cols{"kind": "system"})
	user := dbfx.Agent(t, "user-agent-control", testRuntimeID, testutil.Cols{"kind": "user"})
	w := inspectTemplate(t, testUserID, testWorkspaceID)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	for _, absent := range []string{system, "system-agent-canary"} {
		if strings.Contains(w.Body.String(), absent) {
			t.Errorf("system agent leaked: %s", absent)
		}
	}
	for _, present := range []string{user, "user-agent-control"} {
		if !strings.Contains(w.Body.String(), present) {
			t.Errorf("user agent missing: %s", present)
		}
	}
}
