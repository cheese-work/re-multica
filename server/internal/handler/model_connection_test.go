package handler

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestModelConnectionSettingsMemberAccess(t *testing.T) {
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	member := f.User(t, "Fixture member", uuid.NewString()+"@example.test")
	f.Member(t, testWorkspaceID, member, "member")

	request := func(method string) *http.Request {
		return withURLParam(newRequestAs(member, method, "/api/workspaces/"+testWorkspaceID+"/model-connection", nil), "id", testWorkspaceID)
	}
	var response map[string]bool
	testutil.Call(t, testHandler.GetModelConnection, request(http.MethodGet)).Want(http.StatusOK).JSON(&response)
	if canManage, ok := response["can_manage"]; !ok || canManage || len(response) != 1 {
		t.Fatalf("unexpected member response: %v", response)
	}
	testutil.Call(t, testHandler.PutModelConnection, request(http.MethodPut)).Want(http.StatusForbidden)
	testutil.Call(t, testHandler.TestModelConnection, request(http.MethodPost)).Want(http.StatusForbidden)
}
