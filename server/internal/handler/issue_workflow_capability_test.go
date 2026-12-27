package handler

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestWorkflowManagementCapabilityParity(t *testing.T) {
	for _, role := range []string{"owner", "admin", "member", "guest"} {
		for _, owned := range []bool{false, true} {
			for _, machine := range []bool{false, true} {
				user := uuid.NewString()
				owner := uuid.NewString()
				if owned {
					owner = user
				}
				member := db.Member{UserID: parseUUID(user), Role: role}
				workflow := db.IssueWorkflow{OwnerID: parseUUID(owner)}
				project := db.Project{LeadType: pgtype.Text{String: "member", Valid: true}, LeadID: parseUUID(owner)}
				r := newRequestAs(user, "PATCH", "/api/issue-workflows/example", nil)
				if machine {
					r.Header.Set("X-Actor-Source", "task_token")
				}
				want := role == "owner" || role == "admin" || (owned && !machine)
				if got := testHandler.canEditIssueWorkflow(r, member, workflow); got != want {
					t.Errorf("workflow %s/owned=%v/machine=%v: got %v want %v", role, owned, machine, got, want)
				}
				if got := testHandler.canManageProjectWorkflow(r, member, project); got != want {
					t.Errorf("project %s/lead=%v/machine=%v: got %v want %v", role, owned, machine, got, want)
				}
				project.LeadType.String = "agent"
				want = role == "owner" || role == "admin"
				if got := testHandler.canManageProjectWorkflow(r, member, project); got != want {
					t.Errorf("agent lead %s: got %v want %v", role, got, want)
				}
			}
		}
	}
}

func TestWorkflowCapabilityLiveDemotionAndRetry(t *testing.T) {
	seedTestCatalog(t)
	workflow := createTestWorkflow(t, "Live capability "+workflowTestSuffix(), "in_progress")
	admin := createTestUserAndMember(t, "admin")
	for _, step := range []struct {
		role string
		code int
	}{
		{"admin", http.StatusOK}, {"member", http.StatusForbidden}, {"admin", http.StatusOK},
	} {
		if _, err := testPool.Exec(t.Context(), "UPDATE member SET role = $1 WHERE user_id = $2 AND workspace_id = $3", step.role, parseUUID(admin), parseUUID(testWorkspaceID)); err != nil {
			t.Fatal(err)
		}
		r := workflowRequest("PATCH", "/api/issue-workflows/"+workflow.ID, map[string]any{"name": "Updated " + workflowTestSuffix()})
		r.Header.Set("X-User-ID", admin)
		testutil.Call(t, testHandler.UpdateIssueWorkflow, withURLParam(r, "id", workflow.ID)).Want(step.code)
	}
}
