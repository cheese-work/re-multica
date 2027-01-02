package handler

import (
	"bytes"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/dbreader"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestProjectDocScopeAndDenial(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	ws := dbfx.Workspace(t, "project docs", "pdoc-"+uuid.NewString())
	alice := dbfx.User(t, "Alice", uuid.NewString()+"@example.test")
	bob := dbfx.User(t, "Bob", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, alice, "owner")
	dbfx.Member(t, ws, bob, "owner")
	project := dbfx.Project(t, "private", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	if _, err := testPool.Exec(t.Context(), "INSERT INTO project_member(project_id,user_id,workspace_id) VALUES ($1,$2,$3)", project, alice, ws); err != nil {
		t.Fatal(err)
	}
	req := func(user, method, path string, body any) *http.Request {
		r := newRequestAs(user, method, path, body)
		r.Header.Set("X-Workspace-ID", ws)
		return r
	}
	var folder DocFolderResponse
	testutil.Call(t, testHandler.CreateDocFolder, req(alice, "POST", "/api/doc-folders", map[string]any{"title": "Project", "visibility": "project", "project_id": project})).Want(201).JSON(&folder)
	var doc DocResponse
	testutil.Call(t, testHandler.CreateDoc, req(alice, "POST", "/api/docs", map[string]any{"title": "Project secret", "content": "scope-canary", "folder_id": folder.ID})).Want(201).JSON(&doc)
	if doc.ProjectID == nil || *doc.ProjectID != project || doc.Visibility != "project" {
		t.Fatalf("scope not inherited: %+v", doc)
	}
	for _, tc := range []struct {
		h            http.HandlerFunc
		method, path string
		body         any
	}{
		{testHandler.GetDoc, "GET", "", nil},
		{testHandler.ListDocVersions, "GET", "/versions", nil},
		{testHandler.ListDocComments, "GET", "/comments", nil},
		{testHandler.CreateDocCollabTicket, "POST", "/collab-ticket", nil},
		{testHandler.UpdateDoc, "PATCH", "", map[string]any{"base_revision": 1, "title": "leaked"}},
		{testHandler.MoveDoc, "POST", "/move", map[string]any{"visibility": "workspace"}},
		{testHandler.DeleteDoc, "DELETE", "", nil},
	} {
		testutil.Call(t, tc.h, withURLParam(req(bob, tc.method, "/api/docs/"+doc.ID+tc.path, tc.body), "id", doc.ID)).Want(404)
	}
	for _, viewer := range []string{alice, bob} {
		var tree struct {
			Docs    []DocSummaryResponse
			Folders []DocFolderResponse
		}
		testutil.Call(t, testHandler.ListDocTree, req(viewer, "GET", "/api/docs?scope=project&project_id="+project, nil)).Want(200).JSON(&tree)
		want := 0
		if viewer == alice {
			want = 1
		}
		if len(tree.Docs) != want || len(tree.Folders) != want {
			t.Fatalf("tree for %s: %+v", viewer, tree)
		}
		var search struct{ Docs []SearchDocResponse }
		testutil.Call(t, testHandler.SearchDocs, req(viewer, "GET", "/api/docs/search?q=scope-canary&scope=project", nil)).Want(200).JSON(&search)
		if len(search.Docs) != want {
			t.Fatalf("search for %s: %+v", viewer, search)
		}
	}
	// Deleting even an empty-looking private project must preserve its scope boundary.
	dbfx.Member(t, ws, dbfx.User(t, "other", uuid.NewString()+"@example.test"), "member")
	testutil.Call(t, testHandler.DeleteProject, withURLParam(req(alice, "DELETE", "/api/projects/"+project, nil), "id", project)).Want(409)

	// Mentions do not notify a workspace owner outside the project.
	testutil.Call(t, testHandler.CreateDocComment, withURLParam(req(alice, "POST", "/comments", map[string]any{"content": "[@Bob](mention://member/" + bob + ")", "anchor_quote": "scope-canary"}), "id", doc.ID)).Want(201)
	if n := dbfx.Count(t, "SELECT count(*) FROM inbox_item WHERE workspace_id=$1 AND recipient_id=$2", ws, bob); n != 0 {
		t.Fatalf("hidden doc mention leaked %d inbox rows", n)
	}
	guest := dbfx.User(t, "Guest", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, guest, "guest")
	if _, err := testPool.Exec(t.Context(), "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, guest); err != nil {
		t.Fatal(err)
	}
	testutil.Call(t, testHandler.GetDoc, withURLParam(req(guest, "GET", "/doc", nil), "id", doc.ID)).Want(404)
	// Agent owner and triggering human must both be members, at enqueue and delivery.
	fx := testutil.New(testPool, ws, alice)
	runtime := fx.Runtime(t, "project-doc-runtime")
	agentID := fx.Agent(t, "Project Bot", runtime, testutil.Cols{"visibility": "workspace"})
	agent, err := testHandler.Queries.GetAgent(t.Context(), parseUUID(agentID))
	if err != nil {
		t.Fatal(err)
	}
	docRow, err := testHandler.Queries.GetDoc(t.Context(), db.GetDocParams{ID: parseUUID(doc.ID), WorkspaceID: parseUUID(ws)})
	if err != nil {
		t.Fatal(err)
	}
	comment, err := testHandler.Queries.CreateDocComment(t.Context(), db.CreateDocCommentParams{ID: parseUUID(uuid.NewString()), WorkspaceID: parseUUID(ws), DocID: docRow.ID, AuthorType: "member", AuthorID: parseUUID(alice), Content: "please review"})
	if err != nil {
		t.Fatal(err)
	}
	task, _, err := testHandler.TaskService.EnqueueDocCommentTask(t.Context(), agent, docRow, comment)
	if err != nil {
		t.Fatal(err)
	}
	if allowed, err := projectaccess.TaskMayBeDelivered(t.Context(), testHandler.Queries, task, agent, pgtype.UUID{}); err != nil || !allowed {
		t.Fatalf("authorized delivery: %v %v", allowed, err)
	}
	if _, err := testPool.Exec(t.Context(), "UPDATE agent SET owner_id=$1 WHERE id=$2", bob, agentID); err != nil {
		t.Fatal(err)
	}
	agent.OwnerID = parseUUID(bob)
	if _, _, err := testHandler.TaskService.EnqueueDocCommentTask(t.Context(), agent, docRow, comment); err == nil {
		t.Fatal("enqueue allowed inaccessible agent owner")
	}
	if allowed, err := projectaccess.TaskMayBeDelivered(t.Context(), testHandler.Queries, task, agent, pgtype.UUID{}); err != nil || allowed {
		t.Fatalf("revoked delivery: %v %v", allowed, err)
	}
	responses := []AgentTaskResponse{{ID: uuidToString(task.ID), Result: "scope-canary", DocID: doc.ID}}
	if err := testHandler.redactHiddenDocTasks(t.Context(), parseUUID(ws), bob, []db.AgentTaskQueue{task}, responses); err != nil {
		t.Fatal(err)
	}
	if !responses[0].Restricted || responses[0].DocID != "" || responses[0].Result != nil {
		t.Fatalf("task metadata leaked: %+v", responses)
	}
	testutil.Call(t, testHandler.ListTaskMessagesByUser, withURLParam(req(bob, "GET", "/task/messages", nil), "taskId", uuidToString(task.ID))).Want(404)
	// A run may read a project, but may not publish by moving the doc to workspace.
	machine := withURLParam(req(alice, "POST", "/move", map[string]any{"visibility": "workspace"}), "id", doc.ID)
	machine.Header.Set("X-Actor-Source", "task_token")
	machine.Header.Set("X-Task-ID", uuidToString(task.ID))
	machine.Header.Set("X-Agent-ID", agentID)
	testutil.Call(t, testHandler.MoveDoc, machine).Want(404)
	// Same-visibility A -> B still checks destination access and propagates the entire subtree.
	other := dbfx.Project(t, "B", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	move := func() *http.Request {
		return withURLParam(req(alice, "POST", "/move", map[string]any{"visibility": "project", "project_id": other}), "id", folder.ID)
	}
	testutil.Call(t, testHandler.MoveDocFolder, move()).Want(404)
	for _, user := range []string{alice, bob} {
		if _, err := testPool.Exec(t.Context(), "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, other, user); err != nil {
			t.Fatal(err)
		}
	}
	var emitted []events.Event
	testHandler.Bus.Subscribe(protocol.EventDocFolderUpdated, func(e events.Event) {
		if e.WorkspaceID == ws {
			emitted = append(emitted, e)
		}
	})
	testutil.Call(t, testHandler.MoveDocFolder, move()).Want(200)
	for _, e := range emitted {
		if e.MemberPrivateUserID == "" {
			t.Fatalf("project move broadcast outside audience: %+v", e)
		}
	}
	var moved DocResponse
	testutil.Call(t, testHandler.GetDoc, withURLParam(req(bob, "GET", "/doc", nil), "id", doc.ID)).Want(200).JSON(&moved)
	if moved.ProjectID == nil || *moved.ProjectID != other {
		t.Fatalf("subtree retained source project: %+v", moved)
	}
	if _, err := testPool.Exec(t.Context(), "DELETE FROM project_member WHERE project_id=$1 AND user_id=$2", other, alice); err != nil {
		t.Fatal(err)
	}
	if allowed, err := projectaccess.TaskMayBeDelivered(t.Context(), testHandler.Queries, task, agent, pgtype.UUID{}); err != nil || allowed {
		t.Fatalf("trigger lost project: %v %v", allowed, err)
	}
	testutil.Call(t, testHandler.GetDoc, withURLParam(req(alice, "GET", "/doc", nil), "id", doc.ID)).Want(404)
	// Restore membership to test deletion of an actual referenced project below.
	if _, err := testPool.Exec(t.Context(), "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, other, alice); err != nil {
		t.Fatal(err)
	}
	project = other
	// A dangling project reference is never treated as workspace-wide.
	if _, err := testPool.Exec(t.Context(), "DELETE FROM project WHERE id=$1", project); err != nil {
		t.Fatal(err)
	}
	testutil.Call(t, testHandler.GetDoc, withURLParam(req(alice, "GET", "/api/docs/"+doc.ID, nil), "id", doc.ID)).Want(404)
}

func TestProjectDocCreationWaitsForProjectDeletion(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	ws := dbfx.Workspace(t, "doc delete race", "pdoc-race-"+uuid.NewString())
	user := dbfx.User(t, "Member", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, user, "member")
	project := dbfx.Project(t, "public", testutil.Cols{"workspace_id": ws})
	held := beginHeldTx(t)
	if _, err := held.queries().LockProjectForDelete(t.Context(), db.LockProjectForDeleteParams{ID: parseUUID(project), WorkspaceID: parseUUID(ws)}); err != nil {
		t.Fatal(err)
	}
	if _, err := held.tx.Exec(t.Context(), "DELETE FROM project WHERE id=$1", project); err != nil {
		t.Fatal(err)
	}
	r := newRequestAs(user, "POST", "/api/docs", map[string]any{"title": "race", "visibility": "project", "project_id": project})
	r.Header.Set("X-Workspace-ID", ws)
	code := runBehind(t, held, func() int { rec := httptest.NewRecorder(); testHandler.CreateDoc(rec, r); return rec.Code })
	if code != 404 {
		t.Fatalf("create across committed delete: %d", code)
	}
	if n := dbfx.Count(t, "SELECT count(*) FROM doc WHERE workspace_id=$1", ws); n != 0 {
		t.Fatalf("dangling docs: %d", n)
	}
}

func TestProjectPluginDocsDenyInstallGrant(t *testing.T) {
	project := dbfx.Project(t, "Plugin project", testutil.Cols{"visibility": "private"})
	doc := collectionDoc(t, "Project secret", "project", testWorkspaceID)
	dbfx.Exec(t, "UPDATE doc SET project_id=$1 WHERE id=$2", project, doc)
	_, token := collectionToken(t, []string{"issues:read", "docs:read", "docs:read:" + doc, "projects:read:" + project})
	page := collectionGet(t, token, "/v1/docs", testHandler.ListPluginDocs, nil, 200)
	if string(page["total"]) != "0" {
		t.Fatalf("named plugin grants widened scope: %s", page["total"])
	}
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.ListPluginDocs, map[string]string{"doc_id": doc}, 404)
	var entries []map[string]any
	if err := json.Unmarshal(page["docs"], &entries); err != nil || len(entries) != 0 {
		t.Fatalf("plugin docs: %s", page["docs"])
	}
}

func TestProjectDocAttachmentHidden(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	ws := dbfx.Workspace(t, "project attachments", "pdoc-att-"+uuid.NewString())
	alice := dbfx.User(t, "Alice", uuid.NewString()+"@example.test")
	bob := dbfx.User(t, "Bob", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, alice, "member")
	dbfx.Member(t, ws, bob, "member")
	project := dbfx.Project(t, "private", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, alice)
	att := dbfx.Insert(t, "attachment", testutil.Cols{"workspace_id": ws, "uploader_type": "member", "uploader_id": alice, "filename": "secret.txt", "url": "https://example.test/secret.txt", "content_type": "text/plain", "size_bytes": 1})
	req := func(user, method, path string, body any) *http.Request {
		r := newRequestAs(user, method, path, body)
		r.Header.Set("X-Workspace-ID", ws)
		return r
	}
	var doc DocResponse
	testutil.Call(t, testHandler.CreateDoc, req(alice, "POST", "/api/docs", map[string]any{"title": "Project attachment", "content": "[secret](/api/attachments/" + att + "/download)", "visibility": "project", "project_id": project})).Want(201).JSON(&doc)
	testutil.Call(t, testHandler.GetAttachmentByID, withURLParam(req(alice, "GET", "/api/attachments/"+att, nil), "id", att)).Want(200)
	testutil.Call(t, testHandler.GetAttachmentByID, withURLParam(req(bob, "GET", "/api/attachments/"+att, nil), "id", att)).Want(404)
}

func TestProjectDocAttachmentOwnershipHistoryAndCapabilities(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	installProxyModeStorage(t)
	store := &mockStorageNoCdn{}
	testHandler.Storage = store
	ws := dbfx.Workspace(t, "attachment scope", "att-scope-"+uuid.NewString())
	alice := dbfx.User(t, "Alice", uuid.NewString()+"@example.test")
	bob := dbfx.User(t, "Bob", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, alice, "member")
	dbfx.Member(t, ws, bob, "member")
	project := dbfx.Project(t, "private", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, alice)
	req := func(user, method, path string, body any) *http.Request {
		r := newRequestAs(user, method, path, body)
		r.Header.Set("X-Workspace-ID", ws)
		return r
	}
	makeFile := func(owner string) string {
		id := uuid.NewString()
		key := "doc/" + id + ".txt"
		store.put(key, []byte("scope canary"))
		return dbfx.Insert(t, "attachment", testutil.Cols{"id": id, "workspace_id": ws, "uploader_type": "member", "uploader_id": owner, "filename": "canary.txt", "url": store.ObjectURL(key), "content_type": "text/plain", "size_bytes": 12})
	}
	link := func(id string) string { return "[file](/api/attachments/" + id + "/download)" }
	old, commentFile, foreign, rawFile := makeFile(alice), makeFile(alice), makeFile(bob), makeFile(alice)
	oldCapability := attachmentCapabilityPath(old, time.Now())
	var doc DocResponse
	testutil.Call(t, testHandler.CreateDoc, req(alice, "POST", "/docs", map[string]any{"title": "History", "content": link(old) + "[raw](" + store.ObjectURL("doc/"+rawFile+".txt") + ")", "visibility": "workspace"})).Want(201).JSON(&doc)
	testutil.Call(t, testHandler.UpdateDoc, withURLParam(req(alice, "PATCH", "/docs", map[string]any{"base_revision": doc.Revision, "content": "current body"}), "id", doc.ID)).Want(200)
	testutil.Call(t, testHandler.CreateDocComment, withURLParam(req(alice, "POST", "/comments", map[string]any{"content": link(commentFile) + link(foreign)}), "id", doc.ID)).Want(201)
	testutil.Call(t, testHandler.MoveDoc, withURLParam(req(alice, "POST", "/move", map[string]any{"visibility": "project", "project_id": project}), "id", doc.ID)).Want(200)
	metadata := func(user, id string) *http.Request {
		return withURLParam(req(user, "GET", "/attachment", nil), "id", id)
	}
	for _, id := range []string{old, commentFile, rawFile} {
		testutil.Call(t, testHandler.GetAttachmentByID, metadata(bob, id)).Want(404)
		testutil.Call(t, testHandler.GetAttachmentByID, metadata(alice, id)).Want(200)
		rows, err := testHandler.Queries.ListAttachmentsByIDs(t.Context(), db.ListAttachmentsByIDsParams{WorkspaceID: parseUUID(ws), AttachmentIds: []pgtype.UUID{parseUUID(id)}})
		if err != nil || len(rows) != 0 {
			t.Fatalf("doc file appeared in issue/chat listing: %v %v", rows, err)
		}
		issue := dbfx.Issue(t, "wider", testutil.Cols{"workspace_id": ws, "creator_id": alice, "creator_type": "member"})
		_, err = testHandler.Queries.LinkAttachmentsToIssue(t.Context(), db.LinkAttachmentsToIssueParams{WorkspaceID: parseUUID(ws), IssueID: parseUUID(issue), AttachmentIds: []pgtype.UUID{parseUUID(id)}})
		if err != nil {
			t.Fatal(err)
		}
		att, err := testHandler.Queries.GetAttachmentByIDOnly(t.Context(), parseUUID(id))
		if err != nil || att.IssueID.Valid || !att.DocID.Valid {
			t.Fatalf("doc file adopted: %+v %v", att, err)
		}
	}
	testutil.Call(t, testHandler.GetAttachmentByID, metadata(bob, foreign)).Want(200)
	// A previously workspace-wide proxy capability cannot survive narrowing.
	testutil.Call(t, testHandler.DownloadAttachmentWithCapability, withURLParam(httptest.NewRequest("GET", oldCapability, nil), "id", old)).Want(404)
	var signed AttachmentResponse
	testutil.Call(t, testHandler.GetAttachmentByID, metadata(alice, old)).Want(200).JSON(&signed)
	if !strings.Contains(signed.DownloadURL, "uid=") || strings.Contains(signed.URL, "cdn.example.com") {
		t.Fatalf("unguarded doc URL: %+v", signed)
	}
	redeem := func(path string, want int) {
		t.Helper()
		response := testutil.Call(t, testHandler.DownloadAttachmentWithCapability, withURLParam(httptest.NewRequest("GET", path, nil), "id", old)).Want(want)
		_ = response
	}
	redeem(signed.DownloadURL, 200)
	exp := time.Now().Add(attachmentCapabilityTTL).Unix()
	legacyQuery := url.Values{"doc_user": {alice}, "exp": {strconv.FormatInt(exp, 10)}}
	legacyQuery.Set("sig", signAttachmentCapabilityIntent(old, exp, docCapabilityIntent("", legacyQuery)))
	legacyCapability := "/api/attachments/" + old + "/signed-download?" + legacyQuery.Encode()
	redeem(legacyCapability, 200)
	parsed, err := url.Parse(signed.DownloadURL)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	q.Set("uid", bob)
	parsed.RawQuery = q.Encode()
	redeem(parsed.String(), 403)
	// The same minted URL is denied after membership is removed.
	dbfx.Exec(t, "DELETE FROM project_member WHERE workspace_id=$1 AND project_id=$2 AND user_id=$3", ws, project, alice)
	redeem(signed.DownloadURL, 404)
	redeem(legacyCapability, 404)
	testutil.Call(t, testHandler.DownloadAttachment, withURLParam(req(alice, "GET", "/download", nil), "id", old)).Want(404)
	dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, alice)
	redeem(signed.DownloadURL, 200)
	// Removing the doc leaves a missing owner, never a workspace file.
	testutil.Call(t, testHandler.DeleteDoc, withURLParam(req(alice, "DELETE", "/doc", nil), "id", doc.ID)).Want(204)
	redeem(signed.DownloadURL, 404)
}

func TestProjectDocUploadBindsBeforeFirstSave(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	installProxyModeStorage(t)
	testHandler.Storage = &mockStorageNoCdn{}
	ws := dbfx.Workspace(t, "doc upload", "doc-up-"+uuid.NewString())
	alice := dbfx.User(t, "Alice", uuid.NewString()+"@example.test")
	bob := dbfx.User(t, "Bob", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, alice, "member")
	dbfx.Member(t, ws, bob, "member")
	project := dbfx.Project(t, "secret", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, alice)
	req := func(user, method string, body any) *http.Request {
		r := newRequestAs(user, method, "/docs", body)
		r.Header.Set("X-Workspace-ID", ws)
		return r
	}
	var doc DocResponse
	testutil.Call(t, testHandler.CreateDoc, req(alice, "POST", map[string]any{"title": "Upload", "visibility": "project", "project_id": project})).Want(201).JSON(&doc)
	upload := func(user string, want int) AttachmentResponse {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		part, err := form.CreateFormFile("file", "scope.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write([]byte("upload canary"))
		_ = form.WriteField("doc_id", doc.ID)
		_ = form.Close()
		r := httptest.NewRequest("POST", "/api/upload-file", &body)
		r.Header.Set("Content-Type", form.FormDataContentType())
		r.Header.Set("X-User-ID", user)
		r.Header.Set("X-Workspace-ID", ws)
		var att AttachmentResponse
		res := testutil.Call(t, testHandler.UploadFile, r).Want(want)
		if want == 200 {
			res.JSON(&att)
		}
		return att
	}
	upload(bob, 404)
	att := upload(alice, 200)
	if strings.Contains(att.URL, "cdn.example.com") || strings.Contains(att.MarkdownURL, "cdn.example.com") {
		t.Fatalf("upload leaked storage URL: %+v", att)
	}
	row, err := testHandler.Queries.GetAttachmentByIDOnly(t.Context(), parseUUID(att.ID))
	if err != nil || row.DocID != parseUUID(doc.ID) {
		t.Fatalf("upload not owned: %+v %v", row, err)
	}
	testutil.Call(t, testHandler.GetAttachmentByID, withURLParam(req(bob, "GET", nil), "id", att.ID)).Want(404)
}

func TestProjectDocWriteFlagDoesNotDisableReadProtection(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", false)
	ws := dbfx.Workspace(t, "flag", "doc-flag-"+uuid.NewString())
	user := dbfx.User(t, "User", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, user, "member")
	project := dbfx.Project(t, "private", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	r := newRequestAs(user, "POST", "/docs", map[string]any{"title": "No rollout", "visibility": "project", "project_id": project})
	r.Header.Set("X-Workspace-ID", ws)
	testutil.Call(t, testHandler.CreateDoc, r).Want(403)
	doc := dbfx.Insert(t, "doc", testutil.Cols{"workspace_id": ws, "title": "hidden", "visibility": "project", "project_id": project, "created_by_type": "member", "created_by_id": user, "updated_by_type": "member", "updated_by_id": user})
	get := withURLParam(newRequestAs(user, "GET", "/docs", nil), "id", doc)
	get.Header.Set("X-Workspace-ID", ws)
	testutil.Call(t, testHandler.GetDoc, get).Want(404)
}

func TestProjectDocWorkspaceProjectAndGuestRoles(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	ws := dbfx.Workspace(t, "workspace project docs", "scope-ws-"+uuid.NewString())
	author := dbfx.User(t, "Author", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, author, "member")
	project := dbfx.Project(t, "workspace project", testutil.Cols{"workspace_id": ws, "visibility": "workspace"})
	req := func(user, method string, body any) *http.Request {
		r := newRequestAs(user, method, "/docs", body)
		r.Header.Set("X-Workspace-ID", ws)
		return r
	}
	var doc DocResponse
	testutil.Call(t, testHandler.CreateDoc, req(author, "POST", map[string]any{"title": "Workspace project doc", "visibility": "project", "project_id": project})).Want(201).JSON(&doc)
	for _, role := range []string{"owner", "admin", "member", "guest"} {
		user := dbfx.User(t, role, uuid.NewString()+"@example.test")
		dbfx.Member(t, ws, user, role)
		want := 200
		if role == "guest" {
			want = 404
		}
		testutil.Call(t, testHandler.GetDoc, withURLParam(req(user, "GET", nil), "id", doc.ID)).Want(want)
	}
}

func TestProjectDocDiscussionFitsOneConnection(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	ws := dbfx.Workspace(t, "one connection project", "one-doc-"+uuid.NewString())
	user := dbfx.User(t, "User", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, user, "member")
	project := dbfx.Project(t, "private", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, user)
	req := func(method string, body any) *http.Request {
		r := newRequestAs(user, method, "/docs", body)
		r.Header.Set("X-Workspace-ID", ws)
		return r
	}
	var doc DocResponse
	testutil.Call(t, testHandler.CreateDoc, req("POST", map[string]any{"title": "One connection", "visibility": "project", "project_id": project})).Want(201).JSON(&doc)
	cfg, err := pgxpool.ParseConfig(testutil.DatabaseURL())
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	priorQueries, priorTx := testHandler.Queries, testHandler.TxStarter
	testHandler.Queries, testHandler.TxStarter = db.New(pool), pool
	defer func() { testHandler.Queries, testHandler.TxStarter = priorQueries, priorTx }()
	testutil.Call(t, testHandler.CreateDocComment, withURLParam(req("POST", map[string]any{"content": "single connection"}), "id", doc.ID)).Want(201)
}

func TestProjectDocNarrowingRequiresReclaimAuthority(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	ws := dbfx.Workspace(t, "Narrowing", "doc-narrow-"+uuid.NewString())
	alice := dbfx.User(t, "Creator", uuid.NewString()+"@example.test")
	bob := dbfx.User(t, "Mover", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, alice, "owner")
	dbfx.Member(t, ws, bob, "member")
	project := dbfx.Project(t, "Private", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, bob)
	req := func(user, method, path string, body any) *http.Request {
		r := newRequestAs(user, method, path, body)
		r.Header.Set("X-Workspace-ID", ws)
		return r
	}
	var folder DocFolderResponse
	testutil.Call(t, testHandler.CreateDocFolder, req(bob, "POST", "/folders", map[string]any{"title": "Mover folder"})).Want(201).JSON(&folder)
	var doc DocResponse
	testutil.Call(t, testHandler.CreateDoc, req(alice, "POST", "/docs", map[string]any{"title": "Creator's doc", "folder_id": folder.ID})).Want(201).JSON(&doc)
	dest := map[string]any{"visibility": "project", "project_id": project}
	testutil.Call(t, testHandler.MoveDoc, withURLParam(req(bob, "POST", "/move", dest), "id", doc.ID)).Want(403)
	testutil.Call(t, testHandler.MoveDocFolder, withURLParam(req(bob, "POST", "/move", dest), "id", folder.ID)).Want(403)
	testutil.Call(t, testHandler.GetDoc, withURLParam(req(alice, "GET", "/doc", nil), "id", doc.ID)).Want(200)
	// A workspace project preserves the shared audience and needs no reclaim authority.
	publicProject := dbfx.Project(t, "Workspace project", testutil.Cols{"workspace_id": ws, "visibility": "workspace"})
	testutil.Call(t, testHandler.MoveDocFolder, withURLParam(req(bob, "POST", "/move", map[string]any{"visibility": "project", "project_id": publicProject}), "id", folder.ID)).Want(200)
	testutil.Call(t, testHandler.GetDoc, withURLParam(req(alice, "GET", "/doc", nil), "id", doc.ID)).Want(200)
	testutil.Call(t, testHandler.MoveDocFolder, withURLParam(req(bob, "POST", "/move", dest), "id", folder.ID)).Want(403)
	// A creator can narrow their own item, and administrators retain subtree authority.
	var own DocResponse
	testutil.Call(t, testHandler.CreateDoc, req(bob, "POST", "/docs", map[string]any{"title": "Own doc"})).Want(201).JSON(&own)
	testutil.Call(t, testHandler.MoveDoc, withURLParam(req(bob, "POST", "/move", dest), "id", own.ID)).Want(200)
	dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, alice)
	testutil.Call(t, testHandler.MoveDocFolder, withURLParam(req(alice, "POST", "/move", dest), "id", folder.ID)).Want(200)
}

func TestProjectDocInboxRechecksAccess(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	ws := dbfx.Workspace(t, "Inbox scope", "doc-inbox-"+uuid.NewString())
	alice := dbfx.User(t, "Alice", uuid.NewString()+"@example.test")
	bob := dbfx.User(t, "Bob", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, alice, "owner")
	dbfx.Member(t, ws, bob, "member")
	project := dbfx.Project(t, "Private", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	for _, u := range []string{alice, bob} {
		dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, u)
	}
	req := func(path string) *http.Request {
		r := newRequestAs(bob, "GET", path, nil)
		r.Header.Set("X-Workspace-ID", ws)
		return r
	}
	var doc DocResponse
	r := newRequestAs(alice, "POST", "/docs", map[string]any{"title": "Inbox canary", "visibility": "project", "project_id": project})
	r.Header.Set("X-Workspace-ID", ws)
	testutil.Call(t, testHandler.CreateDoc, r).Want(201).JSON(&doc)
	var ids []string
	for _, archived := range []bool{false, true} {
		for _, kind := range []string{"doc_comment", "doc_mentioned"} {
			ids = append(ids, dbfx.Insert(t, "inbox_item", testutil.Cols{"workspace_id": ws, "recipient_type": "member", "recipient_id": bob, "type": kind, "severity": "info", "title": "Inbox canary", "body": "Secret body", "archived": archived, "details": map[string]any{"doc_id": doc.ID}}))
		}
	}
	replica := &beginCountingPool{Pool: testPool}
	h := *testHandler
	h.ReadSelector = dbreader.New(h.Queries, replica, nil)
	check := func(want int) {
		t.Helper()
		for _, endpoint := range []struct {
			path string
			h    http.HandlerFunc
		}{{"/api/inbox", h.ListInbox}, {"/api/inbox/archived", h.ListArchivedInbox}} {
			var rows []InboxItemResponse
			testutil.Call(t, inboxWorkspaceHandler(endpoint.h), req(endpoint.path)).Want(200).JSON(&rows)
			if len(rows) != want {
				t.Errorf("%s: got %d rows, want %d", endpoint.path, len(rows), want)
			}
		}
		var page archivedInboxPageResponse
		testutil.Call(t, inboxWorkspaceHandler(h.ListArchivedInboxPage), req("/api/inbox/archived/page")).Want(200).JSON(&page)
		if len(page.Items) != want {
			t.Errorf("archive page: got %d, want %d", len(page.Items), want)
		}
		count, err := testHandler.Queries.CountUnreadInbox(t.Context(), db.CountUnreadInboxParams{WorkspaceID: parseUUID(ws), RecipientType: "member", RecipientID: parseUUID(bob)})
		if err != nil || count != int64(want) {
			t.Errorf("unread: %d %v, want %d", count, err, want)
		}
		var facets archivedInboxFacetsResponse
		testutil.Call(t, inboxWorkspaceHandler(h.GetArchivedInboxFacets), req("/api/inbox/archived/facets")).Want(200).JSON(&facets)
		if facets.UnreadCount != int64(want) {
			t.Errorf("facets unread %d, want %d", facets.UnreadCount, want)
		}
		var summary []InboxWorkspaceUnreadResponse
		testutil.Call(t, inboxWorkspaceHandler(h.UnreadInboxSummary), req("/api/inbox/unread-summary")).Want(200).JSON(&summary)
		var total int64
		for _, row := range summary {
			if row.WorkspaceID == ws {
				total = row.Count
			}
		}
		if total != int64(want) {
			t.Errorf("summary %d, want %d", total, want)
		}
	}
	check(2)
	dbfx.Exec(t, "DELETE FROM project_member WHERE project_id=$1 AND user_id=$2", project, bob)
	check(0)
	for _, id := range ids {
		r := req("/inbox/" + id + "/read")
		r.Method = "POST"
		testutil.Call(t, inboxWorkspaceHandler(testHandler.MarkInboxRead), withURLParam(r, "id", id)).Want(404)
	}
	dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, bob)
	check(2)
	dbfx.Exec(t, "DELETE FROM doc WHERE id=$1", doc.ID)
	check(0)
	if replica.begins.Load() != 0 {
		t.Fatal("doc inbox permission checks used an eventual replica")
	}
}

func TestProjectDocRunDefaultsToItsProject(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	ws := dbfx.Workspace(t, "Run defaults", "project-default-"+uuid.NewString())
	person := dbfx.User(t, "Trigger", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, person, "member")
	fx := testutil.New(testPool, ws, person)
	runtime := fx.Runtime(t, "Default runtime")
	agent := fx.Agent(t, "Default agent", runtime)
	project := dbfx.Project(t, "Default project", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, person)
	r := newRequestAs(person, "POST", "/docs", map[string]any{"title": "Source", "visibility": "project", "project_id": project})
	r.Header.Set("X-Workspace-ID", ws)
	var source DocResponse
	testutil.Call(t, testHandler.CreateDoc, r).Want(201).JSON(&source)
	task := fx.Task(t, agent, testutil.Cols{"doc_id": source.ID, "originator_user_id": person, "accountable_user_id": person, "runtime_id": runtime, "status": "running"})
	run := middleware.NewTaskRun(parseUUID(person), parseUUID(person), parseUUID(person), parseUUID(person))
	for _, endpoint := range []struct {
		path string
		h    http.HandlerFunc
	}{{"/docs", testHandler.CreateDoc}, {"/folders", testHandler.CreateDocFolder}} {
		r := newRequestAs(person, "POST", endpoint.path, map[string]any{"title": "From project run"})
		r.Header.Set("X-Workspace-ID", ws)
		r.Header.Set("X-Actor-Source", "task_token")
		r.Header.Set("X-Task-ID", task)
		r.Header.Set("X-Agent-ID", agent)
		r = r.WithContext(middleware.WithTaskRun(r.Context(), run))
		var got DocResponse
		testutil.Call(t, testHandler.PreferTrigger(endpoint.h).ServeHTTP, r).Want(201).JSON(&got)
		if got.Visibility != "project" || got.ProjectID == nil || *got.ProjectID != project {
			t.Fatalf("%s widened run context: %+v", endpoint.path, got)
		}
	}
}

func TestProjectDocReclaimFitsOneConnection(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	ws := dbfx.Workspace(t, "Reclaim pool", "doc-reclaim-pool-"+uuid.NewString())
	person := dbfx.User(t, "Creator", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, person, "member")
	fx := testutil.New(testPool, ws, person)
	agent := fx.Agent(t, "Creating agent", fx.Runtime(t, "Creator runtime"))
	project := dbfx.Project(t, "Private", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, person)
	r := newRequestAs(person, "POST", "/docs", map[string]any{"title": "Agent-created"})
	r.Header.Set("X-Workspace-ID", ws)
	var doc DocResponse
	testutil.Call(t, testHandler.CreateDoc, r).Want(201).JSON(&doc)
	dbfx.Exec(t, "UPDATE doc SET created_by_type='agent',created_by_id=$1 WHERE id=$2", agent, doc.ID)
	cfg, err := pgxpool.ParseConfig(testutil.DatabaseURL())
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	h := *testHandler
	h.Queries, h.TxStarter = db.New(pool), pool
	r = newRequestAs(person, "POST", "/move", map[string]any{"visibility": "project", "project_id": project})
	r.Header.Set("X-Workspace-ID", ws)
	testutil.Call(t, h.MoveDoc, withURLParam(r, "id", doc.ID)).Want(200)
}
