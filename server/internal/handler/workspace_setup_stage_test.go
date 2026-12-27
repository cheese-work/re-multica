package handler

import (
	"context"
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func stageSetup(t *testing.T, user, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	api, ok := any(testHandler).(interface {
		StageWorkspaceSetup(http.ResponseWriter, *http.Request)
	})
	if !ok {
		t.Fatal("staging API is missing")
	}
	r := withURLParam(httptest.NewRequest("POST", "/", strings.NewReader(body)), "id", testWorkspaceID)
	chi.RouteContext(r.Context()).URLParams.Add("setupID", id)
	r.Header.Set("X-User-ID", user)
	r.Header.Set("X-Workspace-ID", testWorkspaceID)
	w := httptest.NewRecorder()
	api.StageWorkspaceSetup(w, r)
	return w
}
func TestWorkspaceSetupStage_CopyRetry(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	label := dbfx.Insert(t, "issue_label", testutil.Cols{"workspace_id": testWorkspaceID, "name": "Selected", "color": "red"})
	dbfx.Insert(t, "issue_label", testutil.Cols{"workspace_id": testWorkspaceID, "name": "Excluded", "color": "blue"})
	key := uuid.NewString()
	setupCleanup(t, key)
	body := setupBody(t, strings.Replace(planChoice, `"selections":[]`, `"selections":["`+label+`"]`, 1))
	start := startSetup(t, testUserID, key, body)
	var receipt setupReceipt
	if err := json.Unmarshal(start.Body.Bytes(), &receipt); err != nil || start.Code != 200 {
		t.Fatalf("start %d %s", start.Code, start.Body.String())
	}
	t.Cleanup(func() { testPool.Exec(context.Background(), testutil.DeleteWorkspaceByID, receipt.TargetID) })
	// A trigger observes the quarantine inside the workspace creation transaction.
	ddl := `CREATE FUNCTION rc838_observe() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.id='` + receipt.TargetID + `' AND workspace_execution_ready(ARRAY[NEW.id]) THEN RAISE EXCEPTION 'workspace created without quarantine'; END IF;RETURN NEW;END $$; CREATE TRIGGER rc838_observe AFTER INSERT ON workspace FOR EACH ROW EXECUTE FUNCTION rc838_observe()`
	if err := testutil.ExecDDL(context.Background(), testPool, ddl); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testutil.ExecDDL(context.Background(), testPool, `DROP TRIGGER rc838_observe ON workspace;DROP FUNCTION rc838_observe()`)
	})
	w := stageSetup(t, testUserID, receipt.ID, body)
	if w.Code != 200 {
		t.Fatalf("stage %d %s", w.Code, w.Body.String())
	}
	var n int
	if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM issue_label WHERE workspace_id=$1 AND name='Selected'", receipt.TargetID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("selected labels %d %v", n, err)
	}
	if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM member WHERE workspace_id=$1 AND user_id=$2 AND role='owner'", receipt.TargetID, testUserID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("owner %d %v", n, err)
	}
	for _, table := range []string{"issue_label", "member"} {
		if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM "+table+" WHERE workspace_id=$1", receipt.TargetID).Scan(&n); err != nil || n != 1 {
			t.Fatalf("unexpected %s: %d %v", table, n, err)
		}
	}
	for _, table := range []string{"issue", "agent", "squad", "skill", "autopilot", "project", "workspace_mcp_server"} {
		if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM "+table+" WHERE workspace_id=$1", receipt.TargetID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("excluded %s: %d %v", table, n, err)
		}
	}
	var noContext bool
	if err := testPool.QueryRow(context.Background(), "SELECT context IS NULL FROM workspace WHERE id=$1", receipt.TargetID).Scan(&noContext); err != nil || !noContext {
		t.Fatalf("context copied without opt-in: %v", err)
	}
	again := stageSetup(t, testUserID, receipt.ID, body)
	if again.Code != 200 || again.Body.String() != w.Body.String() {
		t.Fatalf("retry %d %s", again.Code, again.Body.String())
	}
}

func stageFixture(t *testing.T, choice string) (setupReceipt, string) {
	t.Helper()
	key := uuid.NewString()
	setupCleanup(t, key)
	slug := "stage-" + uuid.NewString()
	body := setupBody(t, strings.Replace(choice, "replica-plan-test", slug, 1))
	w := startSetup(t, testUserID, key, body)
	var receipt setupReceipt
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &receipt) != nil {
		t.Fatalf("start %d %s", w.Code, w.Body.String())
	}
	t.Cleanup(func() {
		_, err := testPool.Exec(context.Background(), testutil.DeleteWorkspaceByID, receipt.TargetID)
		if err != nil {
			t.Error(err)
		}
	})
	return receipt, body
}
func TestWorkspaceSetupStage_Metadata(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	_, err := testPool.Exec(context.Background(), "UPDATE workspace SET context='Chosen context' WHERE id=$1", testWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), "UPDATE workspace SET context=NULL WHERE id=$1", testWorkspaceID)
	})
	status := dbfx.Insert(t, "issue_status", testutil.Cols{"workspace_id": testWorkspaceID, "key": "stage_test", "name": "Stage status", "category": "started", "color": "#ff0000", "parks_agent": false})
	wf := dbfx.Insert(t, "issue_workflow", testutil.Cols{"workspace_id": testWorkspaceID, "name": "Stage workflow", "initial_status_key": "stage_test", "steps": `[{"status_key":"stage_test","handler_type":"agent","handler_id":"` + uuid.NewString() + `"}]`})
	project := dbfx.Insert(t, "project", testutil.Cols{"workspace_id": testWorkspaceID, "title": "Stage project", "workflow_id": wf, "visibility": "private"})
	if _, err := testPool.Exec(context.Background(), "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES($1,$2,$3)", testWorkspaceID, project, testUserID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testPool.Exec(context.Background(), "DELETE FROM project_member WHERE project_id=$1", project) })
	choice := strings.Replace(planChoice, `"selections":[]`, `"copy_context":true,"selections":["`+status+`","`+wf+`","`+project+`"]`, 1)
	receipt, body := stageFixture(t, choice)
	w := stageSetup(t, testUserID, receipt.ID, body)
	if w.Code != 200 {
		t.Fatalf("stage %d %s", w.Code, w.Body.String())
	}
	var copy setupStageCopy
	if err := json.Unmarshal(w.Body.Bytes(), &copy); err != nil {
		t.Fatal(err)
	}
	var copiedContext string
	var ready bool
	if err := testPool.QueryRow(context.Background(), "SELECT context,workspace_execution_ready(ARRAY[id]) FROM workspace WHERE id=$1", receipt.TargetID).Scan(&copiedContext, &ready); err != nil || copiedContext != "Chosen context" || ready {
		t.Fatalf("context/quarantine %q %v %v", copiedContext, ready, err)
	}
	var steps string
	if err := testPool.QueryRow(context.Background(), "SELECT steps::text FROM issue_workflow WHERE id=$1", copy.Mapping["workflow"][wf]).Scan(&steps); err != nil || strings.Contains(steps, "handler") {
		t.Fatalf("routing copied %s %v", steps, err)
	}
	var workflow, visibility string
	if err := testPool.QueryRow(context.Background(), "SELECT workflow_id::text,visibility FROM project WHERE id=$1", copy.Mapping["project"][project]).Scan(&workflow, &visibility); err != nil || workflow != copy.Mapping["workflow"][wf] || visibility != "private" {
		t.Fatalf("workflow/visibility %s %s %v", workflow, visibility, err)
	}
	var parks bool
	if err := testPool.QueryRow(context.Background(), "SELECT parks_agent FROM issue_status WHERE id=$1", copy.Mapping["status"][status]).Scan(&parks); err != nil || !parks {
		t.Fatalf("auto-start inherited: %v %v", parks, err)
	}
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, false)
	if err := testPool.QueryRow(context.Background(), "SELECT workspace_execution_ready(ARRAY[$1::uuid])", receipt.TargetID).Scan(&ready); err != nil || ready {
		t.Fatalf("flag-off lifted quarantine %v %v", ready, err)
	}
}
func TestWorkspaceSetupStage_Unresolved(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	wf := dbfx.Insert(t, "issue_workflow", testutil.Cols{"workspace_id": testWorkspaceID, "name": "Unselected workflow", "initial_status_key": "todo"})
	project := dbfx.Insert(t, "project", testutil.Cols{"workspace_id": testWorkspaceID, "title": "Unresolved project", "workflow_id": wf})
	receipt, body := stageFixture(t, strings.Replace(planChoice, `"selections":[]`, `"selections":["`+project+`"]`, 1))
	w := stageSetup(t, testUserID, receipt.ID, body)
	if w.Code != 200 || !strings.Contains(w.Body.String(), wf) {
		t.Fatalf("unresolved %d %s", w.Code, w.Body.String())
	}
	var n int
	if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM project WHERE workspace_id=$1 AND workflow_id IS NULL", receipt.TargetID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("unselected edge %d %v", n, err)
	}
}
func TestWorkspaceSetupStage_RefuseAndRollback(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	for _, mode := range []string{"source", "selection", "taken", "expired", "released", "member", "owner", "flag-off", "allowlist", "disabled", "failure"} {
		t.Run(mode, func(t *testing.T) {
			receipt, body := stageFixture(t, planChoice)
			user := testUserID
			switch mode {
			case "source":
				dbfx.Insert(t, "issue_label", testutil.Cols{"workspace_id": testWorkspaceID, "name": "Source changed", "color": "red"})
			case "selection":
				body = strings.Replace(body, `"selections":[]`, `"selections":["`+testWorkspaceID+`"]`, 1)
			case "taken":
				var req setupStart
				json.Unmarshal([]byte(body), &req)
				dbfx.Workspace(t, "Taken", req.Choice.Target.Slug)
			case "expired":
				testPool.Exec(context.Background(), "UPDATE workspace_setup SET expires_at=now()-interval '1 hour' WHERE id=$1", receipt.ID)
			case "released":
				testPool.Exec(context.Background(), "UPDATE workspace_setup SET reserved_slug=NULL WHERE id=$1", receipt.ID)
			case "member", "owner":
				user = dbfx.User(t, "Other", uuid.NewString()+"@example.test")
				role := "member"
				if mode == "owner" {
					role = "owner"
				}
				dbfx.Member(t, testWorkspaceID, user, role)
			case "flag-off":
				withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, false)
			case "disabled":
				old := testHandler.cfg.DisableWorkspaceCreation
				testHandler.cfg.DisableWorkspaceCreation = true
				t.Cleanup(func() { testHandler.cfg.DisableWorkspaceCreation = old })
			case "allowlist":
				old := testHandler.cfg.WorkspaceCreationAllowedEmails
				testHandler.cfg.WorkspaceCreationAllowedEmails = []string{"nobody@example.test"}
				t.Cleanup(func() { testHandler.cfg.WorkspaceCreationAllowedEmails = old })
			case "failure":
				ddl := `CREATE FUNCTION rc838_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.id='` + receipt.ID + `' THEN RAISE EXCEPTION 'copy commit failed'; END IF;RETURN NEW;END $$; CREATE CONSTRAINT TRIGGER rc838_fail AFTER UPDATE ON workspace_setup DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION rc838_fail()`
				if err := testutil.ExecDDL(context.Background(), testPool, ddl); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					testutil.ExecDDL(context.Background(), testPool, `DROP TRIGGER IF EXISTS rc838_fail ON workspace_setup;DROP FUNCTION IF EXISTS rc838_fail()`)
				})
			}
			w := stageSetup(t, user, receipt.ID, body)
			if w.Code < 400 {
				t.Fatalf("accepted %s: %d %s", mode, w.Code, w.Body.String())
			}
			var n int
			if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM workspace WHERE id=$1", receipt.TargetID).Scan(&n); err != nil || n != 0 {
				t.Fatalf("orphan workspace %d %v", n, err)
			}
			if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM workspace_setup WHERE id=$1 AND staged_copy IS NOT NULL", receipt.ID).Scan(&n); err != nil || n != 0 {
				t.Fatalf("orphan map %d %v", n, err)
			}
			if mode == "failure" {
				testutil.ExecDDL(context.Background(), testPool, `DROP TRIGGER rc838_fail ON workspace_setup;DROP FUNCTION rc838_fail()`)
				if x := stageSetup(t, user, receipt.ID, body); x.Code != 200 {
					t.Fatalf("failure retry %d %s", x.Code, x.Body.String())
				}
			}
		})
	}
}
func TestWorkspaceSetupStage_ConcurrentResume(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	receipt, body := stageFixture(t, planChoice)
	var wg sync.WaitGroup
	out := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); out <- stageSetup(t, testUserID, receipt.ID, body) }()
	}
	wg.Wait()
	close(out)
	for w := range out {
		if w.Code != 200 && w.Code != 409 {
			t.Fatalf("concurrent %d %s", w.Code, w.Body.String())
		}
	}
	// A fresh handler simulates loss of process memory after commit.
	old := testHandler
	clone := *old
	testHandler = &clone
	t.Cleanup(func() { testHandler = old })
	dbfx.Insert(t, "issue_label", testutil.Cols{"workspace_id": testWorkspaceID, "name": "After commit", "color": "blue"})
	w := stageSetup(t, testUserID, receipt.ID, body)
	if w.Code != 200 {
		t.Fatalf("resume %d %s", w.Code, w.Body.String())
	}
	var n int
	if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM workspace WHERE id=$1", receipt.TargetID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("duplicate workspace %d %v", n, err)
	}
}
