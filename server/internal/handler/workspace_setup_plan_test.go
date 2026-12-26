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
	"time"
)

func planSetup(t *testing.T, user, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := withURLParam(httptest.NewRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/setup-plans", strings.NewReader(body)), "id", testWorkspaceID)
	r.Header.Set("X-User-ID", user)
	r.Header.Set("X-Workspace-ID", testWorkspaceID)
	w := httptest.NewRecorder()
	testHandler.PlanWorkspaceSetup(w, r)
	return w
}

const planChoice = `{"target":{"name":"Replica","slug":"replica-plan-test","issue_prefix":"RP"},"selections":[],"overrides":{}}`

func TestPlanWorkspaceSetup_Snapshot(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	label := dbfx.Insert(t, "issue_label", testutil.Cols{"workspace_id": testWorkspaceID, "name": "original", "color": "red"})
	body := strings.Replace(planChoice, `"selections":[]`, `"selections":["`+label+`"]`, 1)
	w := planSetup(t, testUserID, body)
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body.String())
	}
	var first struct {
		Revision  string
		ExpiresAt time.Time `json:"expires_at"`
		Mapping   map[string]string
		Diff      []struct {
			SourceID string `json:"source_id"`
			After    struct{ Name string }
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.Revision == "" || first.Mapping[label] == "" || first.Mapping[label] == label || len(first.Diff) != 2 || !first.ExpiresAt.After(time.Now()) {
		t.Fatalf("bad snapshot: %s", w.Body.String())
	}
	saved := w.Body.String()
	newer := planSetup(t, testUserID, strings.Replace(body, "Replica", "Customized", 1))
	if newer.Code != 200 || strings.Contains(newer.Body.String(), first.Revision) {
		t.Fatalf("revision reused: %s", newer.Body.String())
	}
	if !strings.Contains(saved, "original") || strings.Contains(saved, "Customized") {
		t.Fatal("old snapshot mutated")
	}
}

func TestPlanWorkspaceSetup_Refusals(t *testing.T) {
	if w := planSetup(t, testUserID, planChoice); w.Code != 404 {
		t.Fatalf("default off: %d", w.Code)
	}
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	for _, role := range []string{"admin", "member", "guest", "outsider"} {
		user := dbfx.User(t, role, uuid.NewString()+"@example.test")
		if role != "outsider" {
			dbfx.Member(t, testWorkspaceID, user, role)
		}
		if w := planSetup(t, user, planChoice); w.Code != 403 && w.Code != 404 {
			t.Fatalf("%s: %d", role, w.Code)
		}
	}
	for _, body := range []string{
		strings.Replace(planChoice, `"overrides":{}`, `"env":{"KEY":"secret-canary"}`, 1),
		strings.Replace(planChoice, `"overrides":{}`, `"overrides":{"x":{"mcp_config":"secret-canary"}}`, 1),
		strings.Replace(planChoice, `"selections":[]`, `"selections":["`+uuid.NewString()+`"]`, 1),
		planChoice + ` {}`, `null`,
	} {
		if w := planSetup(t, testUserID, body); w.Code != 400 || strings.Contains(w.Body.String(), "secret-canary") {
			t.Fatalf("input %s: %d %s", body, w.Code, w.Body.String())
		}
	}
	r := withURLParam(newRequest(http.MethodPost, "/", json.RawMessage(planChoice)), "id", testWorkspaceID)
	w := httptest.NewRecorder()
	testHandler.PlanWorkspaceSetup(w, withBoundPAT(r, boundPATWorkspaceID))
	if w.Code != 404 {
		t.Fatalf("bound credential: %d", w.Code)
	}
}

func TestPlanWorkspaceSetup_ConflictsReferencesAndReadOnly(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	agent := dbfx.Agent(t, "plan-agent", testRuntimeID)
	squad := dbfx.Insert(t, "squad", testutil.Cols{"workspace_id": testWorkspaceID, "name": "plan-squad", "leader_id": agent, "creator_id": testUserID})
	body := strings.Replace(planChoice, `"selections":[]`, `"selections":["`+squad+`"]`, 1)
	body = strings.Replace(body, "replica-plan-test", handlerTestWorkspaceSlug, 1)
	tx, err := testPool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(context.Background(), "SET TRANSACTION READ ONLY"); err != nil {
		t.Fatal(err)
	}
	oldDB, oldQ := testHandler.DB, testHandler.Queries
	testHandler.DB, testHandler.Queries = tx, oldQ.WithTx(tx)
	defer func() { testHandler.DB, testHandler.Queries = oldDB, oldQ }()
	w := planSetup(t, testUserID, body)
	if w.Code != 200 {
		t.Fatalf("read only: %d %s", w.Code, w.Body.String())
	}
	var plan struct {
		Blockers   []string
		Unresolved []struct {
			SourceID    string `json:"source_id"`
			ReferenceID string `json:"reference_id"`
		}
		Mapping map[string]string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Blockers) == 0 || len(plan.Unresolved) != 1 || plan.Unresolved[0].ReferenceID != agent || plan.Mapping[agent] != "" {
		t.Fatalf("conflict/reference: %s", w.Body.String())
	}
}

func TestPlanWorkspaceSetup_OverridesAndSelectedReferences(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	agent := dbfx.Agent(t, "source-agent", testRuntimeID, testutil.Cols{"custom_env": `{"KEY":"env-canary"}`, "mcp_config": `{"token":"mcp-canary"}`})
	squad := dbfx.Insert(t, "squad", testutil.Cols{"workspace_id": testWorkspaceID, "name": "source-squad", "leader_id": agent, "creator_id": testUserID})
	body := strings.Replace(planChoice, `"selections":[]`, `"selections":["`+squad+`","`+agent+`"]`, 1)
	body = strings.Replace(body, `"overrides":{}`, `"overrides":{"`+agent+`":{"name":"target-agent"}}`, 1)
	w := planSetup(t, testUserID, body)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var plan struct {
		Mapping      map[string]string
		Dependencies []struct {
			TargetID string `json:"target_id"`
		}
		Unresolved []any
		Blockers   []string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Unresolved) != 0 || len(plan.Blockers) != 0 || len(plan.Dependencies) != 1 || plan.Dependencies[0].TargetID != plan.Mapping[agent] {
		t.Fatalf("remapping: %s", w.Body.String())
	}
	for _, secret := range []string{"env-canary", "mcp-canary"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("secret returned")
		}
	}
	if !strings.Contains(w.Body.String(), "target-agent") {
		t.Fatal("missing override")
	}
	// Name collisions block even when the requested slug is free.
	var existing string
	if err := testPool.QueryRow(context.Background(), "SELECT name FROM workspace WHERE id=$1", testWorkspaceID).Scan(&existing); err != nil {
		t.Fatal(err)
	}
	conflict := strings.Replace(planChoice, `"Replica"`, `"`+existing+`"`, 1)
	w = planSetup(t, testUserID, conflict)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "target_name_taken") {
		t.Fatalf("name conflict: %d %s", w.Code, w.Body.String())
	}
	hidden := dbfx.Project(t, "hidden-plan-project", testutil.Cols{"visibility": "private"})
	w = planSetup(t, testUserID, strings.Replace(planChoice, `"selections":[]`, `"selections":["`+hidden+`"]`, 1))
	if w.Code != 400 {
		t.Fatalf("hidden selection: %d", w.Code)
	}
}

func TestPlanWorkspaceSetup_NameVisibility(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	name := "Foreign-" + uuid.NewString()
	slug := "foreign-" + uuid.NewString()
	foreign := dbfx.Workspace(t, name, slug)
	body := strings.Replace(planChoice, `"Replica"`, `"`+strings.ToUpper(name)+`"`, 1)
	t.Run("foreign name is not exposed", func(t *testing.T) {
		w := planSetup(t, testUserID, body)
		if w.Code != 200 || strings.Contains(w.Body.String(), "target_name_taken") {
			t.Fatalf("foreign name leaked: %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("global slug remains blocked", func(t *testing.T) {
		w := planSetup(t, testUserID, strings.Replace(planChoice, "replica-plan-test", slug, 1))
		if w.Code != 200 || !strings.Contains(w.Body.String(), "target_slug_taken") {
			t.Fatalf("foreign slug not blocked: %d %s", w.Code, w.Body.String())
		}
	})
	dbfx.Member(t, foreign, testUserID, "member")
	t.Run("member name remains blocked", func(t *testing.T) {
		w := planSetup(t, testUserID, body)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "target_name_taken") {
			t.Fatalf("member name not blocked: %d %s", w.Code, w.Body.String())
		}
	})
}
