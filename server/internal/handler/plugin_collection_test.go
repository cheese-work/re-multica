package handler

import (
	"context"
	"encoding/json"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/plugincontract"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func collectionToken(t *testing.T, scopes []string) (string, string) {
	t.Helper()
	id := installPluginForAction(t, scopes)
	token, err := testHandler.PluginService.IssueInstallToken(context.Background(), parseUUID(id))
	if err != nil {
		t.Fatal(err)
	}
	return id, token
}
func collectionGet(t *testing.T, token, path string, handle http.HandlerFunc, params map[string]string, status int) map[string]json.RawMessage {
	t.Helper()
	r := httptest.NewRecorder()
	handle(r, pluginInstallTokenRequest("GET", path, token, nil, params))
	if r.Code != status {
		t.Fatalf("%s: status=%d body=%s", path, r.Code, r.Body.String())
	}
	var out map[string]json.RawMessage
	json.Unmarshal(r.Body.Bytes(), &out)
	return out
}
func TestPluginCollectionIssues(t *testing.T) {
	project := dbfx.Project(t, "Collection public")
	a := dbfx.Issue(t, "Collection a", testutil.Cols{"project_id": project})
	b := dbfx.Issue(t, "Collection b", testutil.Cols{"project_id": project})
	private := dbfx.Project(t, "Collection private", testutil.Cols{"visibility": "private"})
	secret := dbfx.Issue(t, "Collection secret", testutil.Cols{"project_id": private})
	other := dbfx.Workspace(t, "Collection other", "collection-other")
	foreign := dbfx.Issue(t, "Collection foreign", testutil.Cols{"workspace_id": other})
	id, token := collectionToken(t, []string{"issues:read"})
	path := "/v1/issues?project_id=" + project + "&limit=1"
	first := collectionGet(t, token, path, testHandler.ListPluginIssues, nil, 200)
	var total int
	json.Unmarshal(first["total"], &total)
	if total != 2 {
		t.Fatalf("total=%d", total)
	}
	var cursor string
	json.Unmarshal(first["next_cursor"], &cursor)
	if cursor == "" {
		t.Fatal("missing cursor")
	}
	second := collectionGet(t, token, path+"&cursor="+cursor, testHandler.ListPluginIssues, nil, 200)
	var issues []struct{ ID string }
	json.Unmarshal(first["issues"], &issues)
	if len(issues) != 1 || issues[0].ID != b {
		t.Fatalf("first=%s a=%s", first["issues"], a)
	}
	json.Unmarshal(second["issues"], &issues)
	if len(issues) != 1 || issues[0].ID != a {
		t.Fatalf("second=%s", second["issues"])
	}
	for _, pid := range []string{private} {
		page := collectionGet(t, token, "/v1/issues?project_id="+pid, testHandler.ListPluginIssues, nil, 200)
		if string(page["total"]) != "0" {
			t.Fatalf("leaked: %v", page)
		}
	}
	for _, issue := range []string{secret, foreign} {
		collectionGet(t, token, "/v1/issues/"+issue, testHandler.GetPluginIssue, map[string]string{"issue_ref": issue}, 404)
	}
	collectionGet(t, token, "/v1/issues?cursor=bad", testHandler.ListPluginIssues, nil, 400)
	collectionGet(t, token, "/v1/issues?status_category=bad", testHandler.ListPluginIssues, nil, 400)
	_, err := testHandler.Queries.SetPluginInstallationEnabled(context.Background(), db.SetPluginInstallationEnabledParams{ID: parseUUID(id), Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	collectionGet(t, token, path, testHandler.ListPluginIssues, nil, 403)
}
func collectionDoc(t *testing.T, title, visibility, ws string) string {
	t.Helper()
	return dbfx.Insert(t, "doc", testutil.Cols{"workspace_id": ws, "title": title, "content": "Synthetic content", "visibility": visibility, "owner_id": testUserID, "created_by_type": "member", "created_by_id": testUserID, "updated_by_type": "member", "updated_by_id": testUserID})
}
func TestPluginCollectionDocs(t *testing.T) {
	a := collectionDoc(t, "Public a", "workspace", testWorkspaceID)
	b := collectionDoc(t, "Public b", "workspace", testWorkspaceID)
	secret := collectionDoc(t, "Private", "private", testWorkspaceID)
	other := dbfx.Workspace(t, "Docs other", "docs-other")
	foreign := collectionDoc(t, "Foreign", "workspace", other)
	_, token := collectionToken(t, []string{"docs:read"})
	page := collectionGet(t, token, "/v1/docs?limit=1", testHandler.ListPluginDocs, nil, 200)
	if string(page["total"]) != "2" {
		t.Fatalf("page=%v", page)
	}
	var cursor string
	json.Unmarshal(page["next_cursor"], &cursor)
	if cursor == "" {
		t.Fatal("missing cursor")
	}
	second := collectionGet(t, token, "/v1/docs?limit=1&cursor="+cursor, testHandler.ListPluginDocs, nil, 200)
	if string(second["total"]) != "2" {
		t.Fatal("lost total")
	}
	empty := collectionGet(t, token, "/v1/docs?cursor=ffffffff-ffff-ffff-ffff-ffffffffffff", testHandler.ListPluginDocs, nil, 200)
	if string(empty["total"]) != "2" || string(empty["docs"]) != "[]" {
		t.Fatalf("empty page=%v", empty)
	}
	for _, id := range []string{a, b} {
		out := collectionGet(t, token, "/v1/docs/"+id, testHandler.GetPluginDoc, map[string]string{"doc_id": id}, 200)
		if string(out["content"]) != `"Synthetic content"` {
			t.Fatal("missing content")
		}
	}
	for _, id := range []string{secret, foreign} {
		collectionGet(t, token, "/v1/docs/"+id, testHandler.GetPluginDoc, map[string]string{"doc_id": id}, 404)
	}
	collectionGet(t, token, "/v1/docs?limit=0", testHandler.ListPluginDocs, nil, 400)
	collectionGet(t, token, "/v1/docs?cursor=bad", testHandler.ListPluginDocs, nil, 400)
}
func TestPluginCollectionNamedPrivateGrants(t *testing.T) {
	project := dbfx.Project(t, "Granted private", testutil.Cols{"visibility": "private"})
	issue := dbfx.Issue(t, "Granted issue", testutil.Cols{"project_id": project})
	doc := collectionDoc(t, "Granted doc", "private", testWorkspaceID)
	_, token := collectionToken(t, []string{"issues:read", "docs:read", "projects:read:" + project, "docs:read:" + doc})
	page := collectionGet(t, token, "/v1/issues?project_id="+project, testHandler.ListPluginIssues, nil, 200)
	if string(page["total"]) != "1" {
		t.Fatalf("page=%v", page)
	}
	collectionGet(t, token, "/v1/issues/"+issue, testHandler.GetPluginIssue, map[string]string{"issue_ref": issue}, 200)
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.GetPluginDoc, map[string]string{"doc_id": doc}, 200)
	// A different installation receives no inherited grant.
	_, token = collectionToken(t, []string{"issues:read", "docs:read"})
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.GetPluginDoc, map[string]string{"doc_id": doc}, 404)
}

func TestPluginCollectionCallbackAndDisabledDocs(t *testing.T) {
	withCallbackTokens(t)
	id, token := collectionToken(t, []string{"issues:read", "docs:read"})
	granted := dbfx.Issue(t, "Callback granted")
	dbfx.Issue(t, "Callback not granted")
	installation, err := testHandler.Queries.GetPluginInstallation(context.Background(), parseUUID(id))
	if err != nil {
		t.Fatal(err)
	}
	callback, err := testHandler.PluginService.Callbacks.Issue(context.Background(), service.HookInvocation{Installation: installation, Hook: plugincontract.Hook{Key: "summarize"}, Trigger: plugincontract.TriggerManual, Actor: service.HookActor{Type: "member", ID: parseUUID(testUserID)}, IssueID: parseUUID(granted)})
	if err != nil {
		t.Fatal(err)
	}
	page := collectionGet(t, callback, "/v1/issues", testHandler.ListPluginIssues, nil, 200)
	if string(page["total"]) != "1" {
		t.Fatalf("callback escaped: %v", page)
	}
	collectionGet(t, callback, "/v1/docs", testHandler.ListPluginDocs, nil, 403)
	_, err = testHandler.Queries.SetPluginInstallationEnabled(context.Background(), db.SetPluginInstallationEnabledParams{ID: parseUUID(id), Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	collectionGet(t, token, "/v1/docs", testHandler.ListPluginDocs, nil, 403)
}
func TestPluginCollectionPrivateGrantsRequireAdmin(t *testing.T) {
	withPluginsV1Flag(t, testHandler, true)
	scopes := []string{"issues:read", "projects:read:11111111-1111-4111-8111-111111111111"}
	encoded, _ := json.Marshal(scopes)
	manifest := strings.Replace(handlerTestManifest, `"scopes": ["issues:read", "comments:write", "storage:user"]`, `"scopes": `+string(encoded), 1)
	version := withLocalPluginSource(t, manifest)
	dbfx.Exec(t, "UPDATE member SET role='member' WHERE workspace_id=$1 AND user_id=$2", testWorkspaceID, testUserID)
	t.Cleanup(func() {
		dbfx.Exec(t, "UPDATE member SET role='owner' WHERE workspace_id=$1 AND user_id=$2", testWorkspaceID, testUserID)
	})
	_, err := testHandler.PluginService.InstallPlugin(context.Background(), parseUUID(testWorkspaceID), parseUUID(testUserID), version, scopes)
	if err == nil {
		t.Fatal("non-admin granted private resources")
	}
}
