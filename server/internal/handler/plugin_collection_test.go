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
		out := collectionGet(t, token, "/v1/docs/"+id, testHandler.ListPluginDocs, map[string]string{"doc_id": id}, 200)
		if string(out["content"]) != `"Synthetic content"` {
			t.Fatal("missing content")
		}
	}
	for _, id := range []string{secret, foreign} {
		collectionGet(t, token, "/v1/docs/"+id, testHandler.ListPluginDocs, map[string]string{"doc_id": id}, 404)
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
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.ListPluginDocs, map[string]string{"doc_id": doc}, 200)
	// A different installation receives no inherited grant.
	_, token = collectionToken(t, []string{"issues:read", "docs:read"})
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.ListPluginDocs, map[string]string{"doc_id": doc}, 404)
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

// A named grant belongs to the plugin, never to a session using its surface.
func TestPluginCollectionMemberIgnoresNamedDocGrants(t *testing.T) {
	doc := collectionDoc(t, "Other person private Doc", "private", testWorkspaceID)
	otherUser := dbfx.User(t, "Doc owner", "doc-owner@example.test")
	dbfx.Exec(t, "UPDATE doc SET owner_id=$1 WHERE id=$2", otherUser, doc)
	id, token := collectionToken(t, []string{"docs:read", "docs:read:" + doc})
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.ListPluginDocs, map[string]string{"doc_id": doc}, 200)
	rec := httptest.NewRecorder()
	testHandler.ListPluginDocs(rec, pluginActionRequest("GET", "/v1/docs", id, nil, nil))
	if rec.Code != 200 {
		t.Fatalf("list status=%d body=%s", rec.Code, rec.Body)
	}
	var page struct {
		Docs  []json.RawMessage
		Total int64
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Docs) != 0 || page.Total != 0 {
		t.Fatalf("member inherited installation grant: %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	testHandler.ListPluginDocs(rec, pluginActionRequest("GET", "/v1/docs/"+doc, id, nil, map[string]string{"doc_id": doc}))
	if rec.Code != 404 {
		t.Fatalf("member detail status=%d body=%s", rec.Code, rec.Body)
	}
}
func TestPluginCollectionAdminChoosesGrantsOutsideManifest(t *testing.T) {
	project := dbfx.Project(t, "Admin-chosen project", testutil.Cols{"visibility": "private"})
	issue := dbfx.Issue(t, "Named issue", testutil.Cols{"project_id": project})
	doc := collectionDoc(t, "Admin-chosen Doc", "private", testWorkspaceID)
	id, token := collectionToken(t, []string{"issues:read", "docs:read"})
	installation, err := testHandler.Queries.GetPluginInstallation(context.Background(), parseUUID(id))
	if err != nil {
		t.Fatal(err)
	}
	grant := []string{"issues:read", "docs:read", "projects:read:" + project, "docs:read:" + doc}
	// Non-admin consent cannot add named grants, even outside the manifest.
	dbfx.Exec(t, "UPDATE member SET role='member' WHERE workspace_id=$1 AND user_id=$2", testWorkspaceID, testUserID)
	t.Cleanup(func() {
		dbfx.Exec(t, "UPDATE member SET role='owner' WHERE workspace_id=$1 AND user_id=$2", testWorkspaceID, testUserID)
	})
	denied := httptest.NewRecorder()
	testHandler.InstallPlugin(denied, pluginHandlerRequest("POST", "/plugins", mustCollectionJSON(t, map[string]any{"version_id": uuidToString(installation.PackageVersionID), "granted_scopes": grant}), map[string]string{"id": testWorkspaceID}))
	if denied.Code != 403 {
		t.Fatalf("non-admin grants: %d %s", denied.Code, denied.Body)
	}
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.ListPluginDocs, map[string]string{"doc_id": doc}, 404)
	dbfx.Exec(t, "UPDATE member SET role='owner' WHERE workspace_id=$1 AND user_id=$2", testWorkspaceID, testUserID)
	// The published artifact contains no IDs. Consent names these on installation.
	body := map[string]any{"version_id": uuidToString(installation.PackageVersionID), "granted_scopes": grant}
	rec := httptest.NewRecorder()
	testHandler.InstallPlugin(rec, pluginHandlerRequest("POST", "/plugins", mustCollectionJSON(t, body), map[string]string{"id": testWorkspaceID}))
	if rec.Code != 201 {
		t.Fatalf("admin selected IDs: status=%d body=%s", rec.Code, rec.Body)
	}
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.ListPluginDocs, map[string]string{"doc_id": doc}, 200)
	collectionGet(t, token, "/v1/issues/"+issue, testHandler.GetPluginIssue, map[string]string{"issue_ref": issue}, 200)
	// Reinstalling without the extra grants revokes them on an already issued token.
	body["granted_scopes"] = []string{"issues:read", "docs:read"}
	rec = httptest.NewRecorder()
	testHandler.InstallPlugin(rec, pluginHandlerRequest("POST", "/plugins", mustCollectionJSON(t, body), map[string]string{"id": testWorkspaceID}))
	if rec.Code != 201 {
		t.Fatalf("revoke status=%d body=%s", rec.Code, rec.Body)
	}
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.ListPluginDocs, map[string]string{"doc_id": doc}, 404)
	collectionGet(t, token, "/v1/issues/"+issue, testHandler.GetPluginIssue, map[string]string{"issue_ref": issue}, 404)
}
func mustCollectionJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPluginCollectionReadGrantDoesNotPermitWrites(t *testing.T) {
	project := dbfx.Project(t, "Read only project", testutil.Cols{"visibility": "private"})
	issue := dbfx.Issue(t, "Read only issue", testutil.Cols{"project_id": project})
	_, token := collectionToken(t, []string{"issues:read", "issues:write", "projects:read:" + project})
	collectionGet(t, token, "/v1/issues/"+issue, testHandler.GetPluginIssue, map[string]string{"issue_ref": issue}, 200)
	rec := httptest.NewRecorder()
	testHandler.PatchPluginIssue(rec, pluginInstallTokenRequest("PATCH", "/v1/issues/"+issue, token, map[string]any{"title": "Forbidden edit"}, map[string]string{"issue_ref": issue}))
	if rec.Code != 404 {
		t.Fatalf("read grant authorized mutation: %d %s", rec.Code, rec.Body)
	}
}
func TestPluginCollectionTranscriptHidesPrivateProjects(t *testing.T) {
	withPluginsV1Flag(t, testHandler, true)
	cleanupPluginInstallations(t)
	installationID := installTaskReaderPlugin(t)
	token, err := testHandler.PluginService.IssueInstallToken(context.Background(), parseUUID(installationID))
	if err != nil {
		t.Fatal(err)
	}
	taskID, issueID := seedTranscript(t, "Private transcript")
	collectionGet(t, token, "/v1/tasks/"+taskID+"/messages", testHandler.ListPluginTaskMessages, map[string]string{"task_id": taskID}, 200)
	project := dbfx.Project(t, "Private transcript project", testutil.Cols{"visibility": "private"})
	dbfx.Exec(t, "UPDATE issue SET project_id=$1 WHERE id=$2", project, issueID)
	collectionGet(t, token, "/v1/tasks/"+taskID+"/messages", testHandler.ListPluginTaskMessages, map[string]string{"task_id": taskID}, 404)
}

func installReadGrants(t *testing.T, version string, scopes []string, preserve bool) []string {
	t.Helper()
	rec := httptest.NewRecorder()
	testHandler.InstallPlugin(rec, pluginHandlerRequest("POST", "/plugins", mustCollectionJSON(t, map[string]any{"version_id": version, "granted_scopes": scopes, "preserve_read_grants": preserve}), map[string]string{"id": testWorkspaceID}))
	if rec.Code != 201 {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}
	var body struct {
		GrantedScopes []string `json:"granted_scopes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.GrantedScopes
}
func TestPluginCollectionPreservesCurrentGrants(t *testing.T) {
	project := dbfx.Project(t, "Preserved project", testutil.Cols{"visibility": "private"})
	issue := dbfx.Issue(t, "Preserved issue", testutil.Cols{"project_id": project})
	doc := collectionDoc(t, "Preserved Doc", "private", testWorkspaceID)
	bases := []string{"issues:read", "docs:read"}
	id, token := collectionToken(t, bases)
	installation, err := testHandler.Queries.GetPluginInstallation(context.Background(), parseUUID(id))
	if err != nil {
		t.Fatal(err)
	}
	version := uuidToString(installation.PackageVersionID)
	grants := append(append([]string{}, bases...), "projects:read:"+project, "docs:read:"+doc)
	installReadGrants(t, version, grants, false)
	rec := httptest.NewRecorder()
	testHandler.PreviewPlugin(rec, pluginHandlerRequest("POST", "/plugins/preview", mustCollectionJSON(t, map[string]any{"version_id": version}), map[string]string{"id": testWorkspaceID}))
	var preview struct {
		Retained []string `json:"retained_read_grants"`
	}
	json.Unmarshal(rec.Body.Bytes(), &preview)
	if len(preview.Retained) != 2 {
		t.Fatalf("preview omitted retained grants: %s", rec.Body)
	}
	kept := installReadGrants(t, version, bases, true)
	if len(kept) != 4 {
		t.Fatalf("UI reinstall dropped grants: %v", kept)
	}
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.ListPluginDocs, map[string]string{"doc_id": doc}, 200)
	// A stale UI preview is not a grant: explicit API revocation wins.
	installReadGrants(t, version, append(append([]string{}, bases...), "projects:read:"+project), false)
	installReadGrants(t, version, bases, true)
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.ListPluginDocs, map[string]string{"doc_id": doc}, 404)
	collectionGet(t, token, "/v1/issues/"+issue, testHandler.GetPluginIssue, map[string]string{"issue_ref": issue}, 200)
	installReadGrants(t, version, grants, false)
	manifest := strings.Replace(handlerTestManifest, `"scopes": ["issues:read", "comments:write", "storage:user"]`, `"scopes": ["docs:read"]`, 1)
	manifest = strings.Replace(manifest, `"version": "1.0.0"`, `"version": "1.0.1"`, 1)
	next := withLocalPluginSource(t, manifest)
	kept = installReadGrants(t, next, []string{"docs:read"}, true)
	if len(kept) != 2 || !strings.Contains(strings.Join(kept, ","), "docs:read:"+doc) {
		t.Fatalf("upgrade retained unsupported grants: %v", kept)
	}
}
func TestPluginCollectionCanonicalGrantUUIDs(t *testing.T) {
	project := dbfx.Project(t, "Canonical project", testutil.Cols{"visibility": "private"})
	doc := collectionDoc(t, "Canonical Doc", "private", testWorkspaceID)
	id, _ := collectionToken(t, []string{"issues:read", "docs:read"})
	installation, err := testHandler.Queries.GetPluginInstallation(context.Background(), parseUUID(id))
	if err != nil {
		t.Fatal(err)
	}
	scopes := installReadGrants(t, uuidToString(installation.PackageVersionID), []string{"issues:read", "docs:read", "projects:read:" + strings.ToUpper(project), "docs:read:" + strings.ReplaceAll(doc, "-", "")}, false)
	joined := strings.Join(scopes, ",")
	if !strings.Contains(joined, "projects:read:"+project) || !strings.Contains(joined, "docs:read:"+doc) {
		t.Fatalf("noncanonical grants stored: %v", scopes)
	}
}
