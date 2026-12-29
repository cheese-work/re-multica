package handler

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func draftChoice(ids ...string) string {
	selected, _ := json.Marshal(ids)
	return strings.Replace(planChoice, `"selections":[]`, `"selections":`+string(selected), 1)
}

func assertDraftState(t *testing.T, query string, args ...any) {
	t.Helper()
	var ok bool
	if err := testPool.QueryRow(t.Context(), query, args...).Scan(&ok); err != nil || !ok {
		t.Fatalf("expected true for %s: %v", query, err)
	}
}

func TestWorkspaceSetupStage_InertDrafts(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	agent := dbfx.Agent(t, "draft leader", testRuntimeID, testutil.Cols{
		"description": "draft description", "instructions": "draft instructions", "model": "model-preview",
		"runtime_config": `{"runtime":"canary"}`, "custom_args": `["args-canary"]`, "custom_env": `{"SECRET":"env-canary"}`,
		"mcp_config": `{"server":"mcp-canary"}`, "permission_mode": "public_to",
	})
	dbfx.Insert(t, "agent_invocation_target", testutil.Cols{"agent_id": agent, "target_type": "workspace", "target_id": testWorkspaceID})
	peer := dbfx.Agent(t, "draft peer", testRuntimeID)
	excluded := dbfx.Agent(t, "excluded draft", testRuntimeID)
	skill := dbfx.Insert(t, "skill", testutil.Cols{
		"workspace_id": testWorkspaceID, "name": "draft skill", "content": "skill instructions",
		"visibility": "members", "created_by": testUserID, "config": `{"hooks":["source-hook"]}`,
	})
	dbfx.Insert(t, "skill_file", testutil.Cols{"skill_id": skill, "path": "notes.md", "content": "supporting file"})
	if _, err := testPool.Exec(t.Context(), "INSERT INTO agent_skill(agent_id,skill_id) VALUES($1,$2)", agent, skill); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := testPool.Exec(context.Background(), "DELETE FROM agent_skill WHERE agent_id=$1 AND skill_id=$2", agent, skill); err != nil {
			t.Error(err)
		}
	})
	squadColumns := testutil.Cols{
		"workspace_id": testWorkspaceID, "name": "draft squad", "leader_id": agent, "creator_id": testUserID,
		"handoff_mode": "direct",
	}
	squad := dbfx.Insert(t, "squad", squadColumns)
	secondSquad := dbfx.Insert(t, "squad", squadColumns)
	roles := map[string]string{agent: "lead reviewer", peer: "observer"}
	for kind, members := range map[string][]string{"agent": {agent, peer, excluded}, "member": {testUserID}} {
		for _, id := range members {
			dbfx.Insert(t, "squad_member", testutil.Cols{"squad_id": squad, "member_type": kind, "member_id": id, "role": roles[id]})
		}
	}
	choice := strings.Replace(draftChoice(agent, peer, skill, squad, secondSquad), `"overrides":{}`,
		`"overrides":{"`+agent+`":{"name":"renamed leader"}}`, 1)
	t.Run("role edit makes plan stale", func(t *testing.T) {
		receipt, body := stageFixture(t, choice)
		roles[agent] = "incident lead"
		if _, err := testPool.Exec(t.Context(), "UPDATE squad_member SET role=$1 WHERE squad_id=$2 AND member_type='agent' AND member_id=$3", roles[agent], squad, agent); err != nil {
			t.Fatal(err)
		}
		if w := stageSetup(t, testUserID, receipt.ID, body); w.Code != 409 || !strings.Contains(w.Body.String(), "stale plan") {
			t.Fatalf("stage after role-only edit: want 409 stale plan, got %d %s", w.Code, w.Body.String())
		}
		assertDraftState(t, `SELECT staged_copy IS NULL AND NOT EXISTS(SELECT 1 FROM workspace WHERE id=$2)
			FROM workspace_setup WHERE id=$1`, receipt.ID, receipt.TargetID)
	})
	receipt, body := stageFixture(t, choice)
	out := make(chan *httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { out <- stageSetup(t, testUserID, receipt.ID, body) })
	}
	wg.Wait()
	close(out)

	var saved string
	for w := range out {
		switch w.Code {
		case 200:
			if saved != "" && saved != w.Body.String() {
				t.Fatal("concurrent calls returned different mappings")
			}
			saved = w.Body.String()
		case 409: // A serializable loser may retry the same request.
		default:
			t.Fatalf("stage %d %s", w.Code, w.Body.String())
		}
	}
	if saved == "" {
		t.Fatal("neither staging call committed")
	}
	if w := stageSetup(t, testUserID, receipt.ID, body); w.Code != 200 || w.Body.String() != saved {
		t.Fatalf("resume %d %s", w.Code, w.Body.String())
	}
	var stage setupStageCopy
	if err := json.Unmarshal([]byte(saved), &stage); err != nil {
		t.Fatal(err)
	}
	if len(stage.Unresolved) != 1 || stage.Unresolved[0].ReferenceID != excluded || stage.Unresolved[0].SourceID != squad {
		t.Fatalf("unresolved: %+v", stage.Unresolved)
	}
	target := receipt.TargetID
	dstAgent, dstPeer := stage.Mapping["agent"][agent], stage.Mapping["agent"][peer]
	dstSkill, dstSquad := stage.Mapping["skill"][skill], stage.Mapping["squad"][squad]
	assertDraftState(t, `SELECT count(*)=2 FROM agent WHERE workspace_id=$1`, target)
	assertDraftState(t, `SELECT count(*)=2 FROM squad WHERE workspace_id=$1`, target)
	assertDraftState(t, `SELECT count(*)=1 FROM skill WHERE workspace_id=$1`, target)
	assertDraftState(t, `SELECT name='renamed leader' AND description='draft description' AND instructions='draft instructions'
		AND model='model-preview' AND owner_id IS NULL AND runtime_id IS NULL AND runtime_config='{}'
		AND custom_args='[]' AND custom_env='{}' AND mcp_config IS NULL AND permission_mode='private'
		AND custom_args_sealed IS NULL AND custom_env_sealed IS NULL AND mcp_config_sealed IS NULL
		AND NOT EXISTS(SELECT 1 FROM agent_invocation_target WHERE agent_id=$1)
		FROM agent WHERE id=$1 AND workspace_id=$2`, dstAgent, target)
	assertDraftState(t, `SELECT content='skill instructions' AND config='{}' AND visibility='members' AND cardinality(visible_to)=0
		AND NOT EXISTS(SELECT 1 FROM agent_skill WHERE skill_id=$1)
		FROM skill WHERE id=$1 AND workspace_id=$2`, dstSkill, target)
	assertDraftState(t, `SELECT count(*)=1 FROM skill_file WHERE skill_id=$1 AND path='notes.md' AND content='supporting file'`, dstSkill)
	assertDraftState(t, `SELECT leader_id=$2 AND handoff_mode='leader' FROM squad WHERE id=$1 AND workspace_id=$3`, dstSquad, dstAgent, target)
	assertDraftState(t, `SELECT count(*)=2 AND bool_and(member_type='agent' AND member_id IN ($2,$3)) FROM squad_member WHERE squad_id=$1`, dstSquad, dstAgent, dstPeer)
	assertDraftState(t, `SELECT role=$3 FROM squad_member WHERE squad_id=$1 AND member_type='agent' AND member_id=$2`, dstSquad, dstAgent, roles[agent])
	assertDraftState(t, `SELECT role=$3 FROM squad_member WHERE squad_id=$1 AND member_type='agent' AND member_id=$2`, dstSquad, dstPeer, roles[peer])
	assertDraftState(t, `SELECT count(*)=1 AND bool_and(member_type='agent' AND member_id=$2 AND role='')
		FROM squad_member WHERE squad_id=$1`, stage.Mapping["squad"][secondSquad], dstAgent)
	assertDraftState(t, `SELECT NOT workspace_execution_ready(ARRAY[$1::uuid])
		AND NOT EXISTS(SELECT 1 FROM autopilot WHERE workspace_id=$1)
		AND NOT EXISTS(SELECT 1 FROM agent_task_queue WHERE agent_id IN ($2,$3))`, target, dstAgent, dstPeer)
}

func TestWorkspaceSetupStage_DraftCopyRollback(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	agent := dbfx.Agent(t, "rollback draft", testRuntimeID)
	skill := dbfx.Insert(t, "skill", testutil.Cols{"workspace_id": testWorkspaceID, "name": "rollback skill"})
	receipt, body := stageFixture(t, draftChoice(agent, skill))
	ddl := `CREATE FUNCTION rc1019_fail_copy() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF NEW.workspace_id='` + receipt.TargetID + `' THEN RAISE EXCEPTION 'copy failed'; END IF; RETURN NEW; END $$;
		CREATE TRIGGER rc1019_fail_copy BEFORE INSERT ON skill FOR EACH ROW EXECUTE FUNCTION rc1019_fail_copy()`
	if err := testutil.ExecDDL(t.Context(), testPool, ddl); err != nil {
		t.Fatal(err)
	}
	drop := `DROP TRIGGER IF EXISTS rc1019_fail_copy ON skill; DROP FUNCTION IF EXISTS rc1019_fail_copy()`
	t.Cleanup(func() { testutil.ExecDDL(context.Background(), testPool, drop) })
	if w := stageSetup(t, testUserID, receipt.ID, body); w.Code != 409 {
		t.Fatalf("failure %d %s", w.Code, w.Body.String())
	}
	assertDraftState(t, `SELECT staged_copy IS NULL AND NOT EXISTS(SELECT 1 FROM workspace WHERE id=$2)
		AND NOT EXISTS(SELECT 1 FROM agent WHERE workspace_id=$2)
		AND NOT EXISTS(SELECT 1 FROM skill WHERE workspace_id=$2)
		FROM workspace_setup WHERE id=$1`, receipt.ID, receipt.TargetID)
	if err := testutil.ExecDDL(t.Context(), testPool, drop); err != nil {
		t.Fatal(err)
	}
	if w := stageSetup(t, testUserID, receipt.ID, body); w.Code != 200 {
		t.Fatalf("retry %d %s", w.Code, w.Body.String())
	}
}

func TestPlanWorkspaceSetup_SquadLeaderRequired(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	agent := dbfx.Agent(t, "required leader", testRuntimeID)
	squad := dbfx.Insert(t, "squad", testutil.Cols{
		"workspace_id": testWorkspaceID, "name": "needs leader", "leader_id": agent, "creator_id": testUserID,
	})
	w := planSetup(t, testUserID, draftChoice(squad))
	var plan workspaceSetupPlan
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &plan) != nil {
		t.Fatalf("plan %d %s", w.Code, w.Body.String())
	}
	if !slices.Contains(plan.Blockers, "squad_leader_required") ||
		len(plan.Unresolved) != 1 || plan.Unresolved[0].ReferenceID != agent {
		t.Fatalf("plan did not identify the required leader: %+v %+v", plan.Blockers, plan.Unresolved)
	}
}

func TestWorkspaceSetupStage_StaleDraft(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	skill := dbfx.Insert(t, "skill", testutil.Cols{"workspace_id": testWorkspaceID, "name": "stale skill"})
	receipt, body := stageFixture(t, draftChoice(skill))
	if _, err := testPool.Exec(t.Context(), "UPDATE skill SET content='edited',revision=revision+1 WHERE id=$1", skill); err != nil {
		t.Fatal(err)
	}
	if w := stageSetup(t, testUserID, receipt.ID, body); w.Code != 409 || !strings.Contains(w.Body.String(), "stale plan") {
		t.Fatalf("stage %d %s", w.Code, w.Body.String())
	}
	assertDraftState(t, `SELECT staged_copy IS NULL AND NOT EXISTS(SELECT 1 FROM workspace WHERE id=$2)
		AND NOT EXISTS(SELECT 1 FROM skill WHERE workspace_id=$2) FROM workspace_setup WHERE id=$1`, receipt.ID, receipt.TargetID)
}
