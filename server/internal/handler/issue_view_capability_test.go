package handler

import (
	"github.com/google/uuid"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"testing"
)

func TestIssueViewManagementCapabilityParity(t *testing.T) {
	for _, role := range []string{"owner", "admin", "member", "guest"} {
		user := createTestUserAndMember(t, role)
		r := newRequestAs(user, "PATCH", "/api/issue-views/example", nil)
		for _, visibility := range []string{"workspace", "private"} {
			for _, owned := range []bool{false, true} {
				owner := testUserID
				if owned {
					owner = user
				}
				view := db.IssueView{WorkspaceID: parseUUID(testWorkspaceID), OwnerID: parseUUID(owner), Visibility: visibility}
				want := owned || (visibility == "workspace" && (role == "owner" || role == "admin"))
				if got := testHandler.canManageIssueView(r, view, user); got != want {
					t.Errorf("%s/%s/owned=%v: got %v want %v", role, visibility, owned, got, want)
				}
			}
		}
	}
	user := uuid.NewString()
	view := db.IssueView{WorkspaceID: parseUUID(testWorkspaceID), OwnerID: parseUUID(testUserID), Visibility: "workspace"}
	if testHandler.canManageIssueView(newRequestAs(user, "PATCH", "/api/issue-views/example", nil), view, user) {
		t.Fatal("missing membership admitted")
	}
	admin := createTestUserAndMember(t, "admin")
	r := newRequestAs(admin, "PATCH", "/api/issue-views/example", nil)
	for _, step := range []struct {
		role string
		want bool
	}{{"admin", true}, {"guest", false}, {"admin", true}} {
		if _, err := testPool.Exec(r.Context(), "UPDATE member SET role = $1 WHERE user_id = $2 AND workspace_id = $3", step.role, parseUUID(admin), parseUUID(testWorkspaceID)); err != nil {
			t.Fatal(err)
		}
		if got := testHandler.canManageIssueView(r, view, admin); got != step.want {
			t.Errorf("demotion/retry %s: %v", step.role, got)
		}
	}

}
