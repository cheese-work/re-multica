package handler

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func setupReviewPlan(t *testing.T, ids []string, overrides string) struct {
	Blockers     []string
	Unresolved   []setupPlanReference
	Dependencies []setupPlanReference
	Mapping      map[string]string
} {
	t.Helper()
	selections, _ := json.Marshal(ids)
	body := strings.Replace(planChoice, `"selections":[]`, `"selections":`+string(selections), 1)
	if overrides != "" {
		body = strings.Replace(body, `"overrides":{}`, `"overrides":`+overrides, 1)
	}
	w := planSetup(t, testUserID, body)
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body.String())
	}
	var plan struct {
		Blockers     []string
		Unresolved   []setupPlanReference
		Dependencies []setupPlanReference
		Mapping      map[string]string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestPlanWorkspaceSetup_SquadMemberEligibility(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	leader := dbfx.Agent(t, "eligible-leader", testRuntimeID)
	archived := dbfx.Agent(t, "archived-member", testRuntimeID, testutil.Cols{"archived_at": time.Now()})
	system := dbfx.Agent(t, "system-member", testRuntimeID, testutil.Cols{"kind": "system"})
	squad := dbfx.Insert(t, "squad", testutil.Cols{"workspace_id": testWorkspaceID, "name": "eligible-squad", "leader_id": leader, "creator_id": testUserID})
	for _, id := range []string{archived, system} {
		dbfx.Insert(t, "squad_member", testutil.Cols{"squad_id": squad, "member_type": "agent", "member_id": id})
	}
	plan := setupReviewPlan(t, []string{squad, leader}, "")
	if len(plan.Unresolved) != 0 || len(plan.Blockers) != 0 || len(plan.Dependencies) != 1 {
		t.Errorf("excluded members block squad: %+v", plan)
	}
	active := dbfx.Agent(t, "active-member", testRuntimeID)
	dbfx.Insert(t, "squad_member", testutil.Cols{"squad_id": squad, "member_type": "agent", "member_id": active})
	plan = setupReviewPlan(t, []string{squad, leader}, "")
	if len(plan.Unresolved) != 1 || plan.Unresolved[0].ReferenceID != active {
		t.Errorf("active member must remain unresolved: %+v", plan)
	}
}

func TestPlanWorkspaceSetup_ProjectLeadReferences(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	lead := dbfx.Agent(t, "project-lead", testRuntimeID)
	for _, field := range []string{"lead_id", "lead_agent_id"} {
		t.Run(field, func(t *testing.T) {
			cols := testutil.Cols{field: lead}
			if field == "lead_id" {
				cols["lead_type"] = "agent"
			}
			project := dbfx.Project(t, "lead-project-"+field, cols)
			plan := setupReviewPlan(t, []string{project}, "")
			if len(plan.Unresolved) != 1 || plan.Unresolved[0].ReferenceID != lead || plan.Mapping[lead] != "" {
				t.Errorf("lead not unresolved: %+v", plan)
			}
			plan = setupReviewPlan(t, []string{project, lead}, "")
			if len(plan.Unresolved) != 0 || len(plan.Dependencies) != 1 || plan.Dependencies[0].TargetID != plan.Mapping[lead] {
				t.Errorf("lead not remapped: %+v", plan)
			}
		})
	}
}

func TestPlanWorkspaceSetup_DuplicateOverrides(t *testing.T) {
	withFeatureFlag(t, testHandler, featureflags.WorkspaceOnboarding, true)
	one := dbfx.Agent(t, "override-one", testRuntimeID)
	two := dbfx.Agent(t, "override-two", testRuntimeID)
	overrides := `{"` + one + `":{"name":"same"},"` + two + `":{"name":"same"}}`
	plan := setupReviewPlan(t, []string{one, two}, overrides)
	if len(plan.Blockers) != 1 || plan.Blockers[0] != "duplicate_item_name" {
		t.Errorf("duplicate names not blocked: %+v", plan)
	}
	plan = setupReviewPlan(t, []string{one, two}, strings.Replace(overrides, `"name":"same"`, `"name":"distinct"`, 1))
	if len(plan.Blockers) != 0 {
		t.Errorf("distinct names blocked: %+v", plan)
	}
}
