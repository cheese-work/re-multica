package main

import (
	"bytes"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestJobRoleDirectoryThroughRouter(t *testing.T) {
	f := workspaceFixture(t)
	firstUser := f.User(t, "First", "first-job-role@example.test")
	secondUser := f.User(t, "Second", "second-job-role@example.test")
	backupUser := f.User(t, "Backup", "backup-job-role@example.test")
	guestUser := f.User(t, "Guest", "guest-job-role@example.test")
	first := f.Member(t, testWorkspaceID, firstUser, "member")
	second := f.Member(t, testWorkspaceID, secondUser, "member")
	backup := f.Member(t, testWorkspaceID, backupUser, "member")
	guest := f.Member(t, testWorkspaceID, guestUser, "guest")
	bystander := f.User(t, "Bystander", "bystander-job-role@example.test", testutil.Cols{"profile_description": "I am the release approver"})
	f.Member(t, testWorkspaceID, bystander, "member")

	listPath := "/api/workspaces/" + testWorkspaceID + "/roles"
	rolePath := listPath + "/release-approver"
	body := map[string]any{"name": "Release approver", "holder_ids": []string{second, first}, "backup_id": backup}
	save := func() string {
		t.Helper()
		resp := authRequest(t, http.MethodPut, rolePath, body)
		wantJobRoleStatus(t, resp, http.StatusOK)
		var result struct{ ID string }
		readJSON(t, resp, &result)
		if result.ID == "" {
			t.Fatal("saved role has no ID")
		}
		return result.ID
	}
	id := save()
	body["name"] = "Release lead"
	if got := save(); got != id {
		t.Fatalf("editing a role changed its ID from %s to %s", id, got)
	}

	resp := authRequest(t, http.MethodGet, listPath, nil)
	wantJobRoleStatus(t, resp, http.StatusOK)
	var directory []struct {
		ID, Key, Name string
		Holders       []struct{ Source string }
	}
	readJSON(t, resp, &directory)
	if len(directory) != 1 || directory[0].ID != id || directory[0].Key != "release-approver" || directory[0].Name != "Release lead" || len(directory[0].Holders) != 3 {
		t.Fatalf("unexpected job role directory: %+v", directory)
	}
	for _, holder := range directory[0].Holders {
		if holder.Source != "manual" {
			t.Fatalf("source = %q, want manual", holder.Source)
		}
	}

	agentID, _ := firstFixtureAgent(t)
	wantJobRoleStatus(t, authRequestWithAgent(t, http.MethodPut, rolePath, body, agentID), http.StatusForbidden)
	memberJWT, err := generateTestJWT(firstUser, "first-job-role@example.test", "First")
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPut, testServer.URL+rolePath, bytes.NewBufferString(`{"name":"Unauthorized edit"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+memberJWT)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	memberWrite, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	wantJobRoleStatus(t, memberWrite, http.StatusForbidden)
	for _, invalid := range []map[string]any{
		{"name": "Missing holders"},
		{"name": "Misspelled holders", "holders_ids": []string{first}},
		{"name": "Null holders", "holder_ids": nil},
		{"name": "Invalid guest", "holder_ids": []string{guest}},
		{"name": "Invalid non-member", "holder_ids": []string{agentID}},
		{"name": "Invalid duplicate", "holder_ids": []string{first}, "backup_id": first},
	} {
		wantJobRoleStatus(t, authRequest(t, http.MethodPut, rolePath, invalid), http.StatusBadRequest)
	}
	expectResolution := func(action, via string, userIDs ...string) {
		t.Helper()
		resp := authRequest(t, http.MethodGet, rolePath+"?action="+action, nil)
		wantJobRoleStatus(t, resp, http.StatusOK)
		var resolution struct {
			Via        string
			Recipients []struct {
				UserID string `json:"user_id"`
			}
		}
		readJSON(t, resp, &resolution)
		var got []string
		for _, recipient := range resolution.Recipients {
			got = append(got, recipient.UserID)
		}
		if resolution.Via != via || !reflect.DeepEqual(got, userIDs) {
			t.Fatalf("resolve %q via %q got %v, want %q %v", action, resolution.Via, got, via, userIDs)
		}
	}
	remove := func(memberID, emptied string) {
		t.Helper()
		resp := authRequest(t, http.MethodDelete, "/api/workspaces/"+testWorkspaceID+"/members/"+memberID, nil)
		wantJobRoleStatus(t, resp, http.StatusNoContent)
		if got := strings.Join(resp.Header.Values("X-Empty-Job-Roles"), ","); got != emptied {
			t.Fatalf("empty roles = %q, want %q", got, emptied)
		}
	}
	expectResolution("approve", "holders", secondUser, firstUser)
	remove(second, "")
	expectResolution("handover", "holders", firstUser)
	remove(first, "")
	expectResolution("approve", "backup", backupUser)
	remove(backup, "release-approver")
	f.Member(t, testWorkspaceID, backupUser, "member")
	for _, action := range []string{"ask", "notify", "handover"} {
		expectResolution(action, "owner", testUserID)
	}
	wantJobRoleStatus(t, authRequest(t, http.MethodPut, rolePath, map[string]any{"name": "Release approver", "holder_ids": []string{}}), http.StatusOK)
	wantJobRoleStatus(t, authRequest(t, http.MethodGet, rolePath+"?action=approve", nil), http.StatusConflict)
	wantJobRoleStatus(t, authRequest(t, http.MethodGet, listPath+"/unknown?action=ask", nil), http.StatusNotFound)
}

func wantJobRoleStatus(t *testing.T, resp *http.Response, want int) {
	t.Helper()
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != want {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s: got HTTP %d, want %d: %s", resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, want, body)
	}
}
