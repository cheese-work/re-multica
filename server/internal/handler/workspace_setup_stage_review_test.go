package handler

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/testutil"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkspaceSetupStage_SourceDeletionKeepsQuarantine(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	source := dbfx.Workspace(t, "Disposable source", "source-"+uuid.NewString())
	dbfx.Member(t, source, testUserID, "owner")
	old := testWorkspaceID
	testWorkspaceID = source
	defer func() { testWorkspaceID = old }()
	receipt, body := stageFixture(t, planChoice)
	if w := stageSetup(t, testUserID, receipt.ID, body); w.Code != 200 {
		t.Fatalf("stage %d %s", w.Code, w.Body.String())
	}
	r := withURLParam(httptest.NewRequest("DELETE", "/", nil), "id", source)
	r.Header.Set("X-User-ID", testUserID)
	r.Header.Set("X-Workspace-ID", source)
	w := httptest.NewRecorder()
	testHandler.DeleteWorkspace(w, r)
	if w.Code != 204 {
		t.Fatalf("delete source %d %s", w.Code, w.Body.String())
	}
	var ready bool
	if err := testPool.QueryRow(context.Background(), "SELECT workspace_execution_ready(ARRAY[$1::uuid])", receipt.TargetID).Scan(&ready); err != nil || ready {
		t.Fatalf("source deletion lifted quarantine: %t %v", ready, err)
	}
	// Control: unrelated workspaces retain normal execution.
	if err := testPool.QueryRow(context.Background(), "SELECT workspace_execution_ready(ARRAY[$1::uuid])", old).Scan(&ready); err != nil || !ready {
		t.Fatalf("ordinary workspace blocked %v", err)
	}
	r = withURLParam(httptest.NewRequest("DELETE", "/", nil), "id", receipt.TargetID)
	r.Header.Set("X-User-ID", testUserID)
	r.Header.Set("X-Workspace-ID", receipt.TargetID)
	w = httptest.NewRecorder()
	testHandler.DeleteWorkspace(w, r)
	if w.Code != 204 {
		t.Fatalf("delete target %d %s", w.Code, w.Body.String())
	}
	var count int
	if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM workspace_setup WHERE id=$1", receipt.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("target deletion left ledger %d %v", count, err)
	}
}
func TestWorkspaceSetupStage_DefaultWorkflowAndBuiltins(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	if err := issuestatus.EnsureNewWorkspace(context.Background(), testHandler.Queries, parseUUID(testWorkspaceID)); err != nil {
		t.Fatal(err)
	}
	wf, err := issueworkflow.EnsureDefault(context.Background(), testHandler.Queries, parseUUID(testWorkspaceID))
	if err != nil {
		t.Fatal(err)
	}
	var done string
	if err := testPool.QueryRow(context.Background(), "SELECT id::text FROM issue_status WHERE workspace_id=$1 AND key='done'", testWorkspaceID).Scan(&done); err != nil {
		t.Fatal(err)
	}
	receipt, body := stageFixture(t, strings.Replace(planChoice, `"selections":[]`, `"selections":["`+uuidToString(wf.ID)+`","`+done+`"]`, 1))
	w := stageSetup(t, testUserID, receipt.ID, body)
	if w.Code != 200 {
		t.Fatalf("stage %d %s", w.Code, w.Body.String())
	}
	var copied setupStageCopy
	if err := json.Unmarshal(w.Body.Bytes(), &copied); err != nil {
		t.Fatal(err)
	}
	t.Run("list-default", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-User-ID", testUserID)
		r.Header.Set("X-Workspace-ID", receipt.TargetID)
		w := httptest.NewRecorder()
		testHandler.ListIssueWorkflows(w, r)
		if w.Code != 200 {
			t.Fatalf("list target workflows %d %s", w.Code, w.Body.String())
		}
		var listed struct {
			Workflows []IssueWorkflowResponse `json:"workflows"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil {
			t.Fatal(err)
		}
		workflows := listed.Workflows
		if len(workflows) != 1 || !workflows[0].IsDefault || workflows[0].ID != copied.Mapping["workflow"][uuidToString(wf.ID)] {
			t.Fatalf("default not mapped: %+v", workflows)
		}
	})
	t.Run("system-status", func(t *testing.T) {
		var system bool
		if err := testPool.QueryRow(context.Background(), "SELECT is_system FROM issue_status WHERE id=$1 AND workspace_id=$2", copied.Mapping["status"][done], receipt.TargetID).Scan(&system); err != nil || !system {
			t.Fatalf("copied done lost system protection: %t %v", system, err)
		}
		var count int
		if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM issue_status WHERE workspace_id=$1 AND is_system", receipt.TargetID).Scan(&count); err != nil || count != 7 {
			t.Fatalf("missing builtin defaults: %d %v", count, err)
		}
	})
	t.Run("settings", func(t *testing.T) {
		var settings string
		if err := testPool.QueryRow(context.Background(), "SELECT settings::text FROM workspace WHERE id=$1", receipt.TargetID).Scan(&settings); err != nil || !strings.Contains(settings, `"agent_git_identity_mode": "bot"`) {
			t.Fatalf("missing safe new workspace settings: %s %v", settings, err)
		}
	})
}
func TestWorkspaceSetupStage_LabelOverrideCollision(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	a := dbfx.Insert(t, "issue_label", testutil.Cols{"workspace_id": testWorkspaceID, "name": "one", "color": "red"})
	b := dbfx.Insert(t, "issue_label", testutil.Cols{"workspace_id": testWorkspaceID, "name": "two", "color": "blue"})
	choice := strings.Replace(planChoice, `"selections":[]`, `"selections":["`+a+`","`+b+`"]`, 1)
	choice = strings.Replace(choice, `"overrides":{}`, `"overrides":{"`+b+`":{"name":"ONE"}}`, 1)
	w := planSetup(t, testUserID, choice)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "duplicate_item_name") {
		t.Fatalf("case-folded label collision not blocked: %d %s", w.Code, w.Body.String())
	}
	// Control: different names remain selectable.
	w = planSetup(t, testUserID, strings.Replace(choice, `"ONE"`, `"THREE"`, 1))
	if w.Code != 200 || strings.Contains(w.Body.String(), "duplicate_item_name") {
		t.Fatalf("distinct label override blocked: %d %s", w.Code, w.Body.String())
	}
}

func TestWorkspaceSetupStage_LabelNamespaces(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	a := dbfx.Insert(t, "issue_label", testutil.Cols{"workspace_id": testWorkspaceID, "name": "namespace", "color": "red", "resource_type": "issue"})
	b := dbfx.Insert(t, "issue_label", testutil.Cols{"workspace_id": testWorkspaceID, "name": "NAMESPACE", "color": "red", "resource_type": "agent"})
	receipt, body := stageFixture(t, strings.Replace(planChoice, `"selections":[]`, `"selections":["`+a+`","`+b+`"]`, 1))
	if w := stageSetup(t, testUserID, receipt.ID, body); w.Code != 200 {
		t.Fatalf("different label namespaces refused: %d %s", w.Code, w.Body.String())
	}
}
