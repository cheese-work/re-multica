package handler

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProjectDocScopeAndDenial(t *testing.T) {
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
	collectionGet(t, token, "/v1/docs/"+doc, testHandler.GetPluginDoc, map[string]string{"doc_id": doc}, 404)
	var entries []map[string]any
	if err := json.Unmarshal(page["docs"], &entries); err != nil || len(entries) != 0 {
		t.Fatalf("plugin docs: %s", page["docs"])
	}
}

func TestProjectDocAttachmentHidden(t *testing.T) {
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
