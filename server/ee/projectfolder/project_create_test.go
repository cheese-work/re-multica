package projectfolder

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestRepositoryProjectFiling(t *testing.T) {
	e := newEnv(t)
	Mount(chi.NewRouter(), testHandler)
	org := e.createFolder(t, "tevo-studio")
	apps := e.createSubfolder(t, "apps", org.ID)
	other := e.createFolder(t, "Other")
	private := e.fx.Project(t, "Private", testutil.Cols{"visibility": "private", "folder_id": other.ID})
	e.fx.InsertNoID(t, "project_member", testutil.Cols{"workspace_id": e.workspaceID, "project_id": private, "user_id": e.ownerID},
		`project_id = $1`, private)

	const base = "https://github.com/"
	e.fx.Exec(t, "UPDATE workspace SET repos=$1 WHERE id=$2",
		`[{"url":"https://github.com/tevo-studio/sample-app"},{"url":"https://github.com/tevo-studio/explicit"},{"url":"https://github.com/elsewhere/unfiled"}]`, e.workspaceID)
	create := func(title, repo string, folder *string) *testutil.Response {
		return testutil.Call(t, testHandler.CreateProjectFromRepo, e.request(e.ownerID, http.MethodPost, "/api/projects/from-repo", map[string]any{
			"title": title, "folder_id": folder,
			"resources": []any{map[string]any{"resource_type": "github_repo", "resource_ref": map[string]string{"url": base + repo}}},
		}))
	}
	for _, tc := range []struct {
		title, repo        string
		explicit, expected *string
	}{
		{"Sample", "tevo-studio/sample-app", nil, &apps.ID},
		{"Explicit", "tevo-studio/explicit", &other.ID, &other.ID},
		{"Unfiled", "elsewhere/unfiled", nil, nil},
	} {
		var result struct {
			handler.ProjectResponse
			FolderID     *string `json:"folder_id"`
			FolderNotice string  `json:"folder_notice"`
		}
		create(tc.title, tc.repo, tc.explicit).Want(http.StatusCreated).JSON(&result)
		t.Cleanup(func() {
			testutil.Call(t, testHandler.DeleteProject, e.request(e.ownerID, http.MethodDelete, "/api/projects/"+result.ID, nil, "id", result.ID)).Want(http.StatusNoContent)
		})
		if !samePtr(result.FolderID, tc.expected) || !samePtr(e.folderOf(t, result.ID), tc.expected) {
			t.Fatalf("%s: expected folder %v in response and storage", tc.title, tc.expected)
		}
		if tc.expected == nil && result.FolderNotice == "" {
			t.Fatal("missing unfiled notice")
		}
		create(tc.title, tc.repo, tc.explicit).Want(http.StatusConflict)
		list := e.list(t, e.memberID)
		for _, p := range list.Filed {
			if p.ProjectID == private {
				t.Fatal("non-member saw private project filing")
			}
		}
	}
	var members int
	e.fx.QueryRow(t, "SELECT count(*) FROM project_member WHERE project_id=$1 AND user_id=$2", private, e.ownerID).Scan(&members)
	if members != 1 || !samePtr(e.folderOf(t, private), &other.ID) {
		t.Fatal("existing private project changed")
	}
}

func TestExplicitProjectFolderCreateRetry(t *testing.T) {
	e := newEnv(t)
	Mount(chi.NewRouter(), testHandler)
	first := e.createFolder(t, "First")
	second := e.createFolder(t, "Second")
	create := func(folder string) *testutil.Response {
		return testutil.Call(t, testHandler.CreateProject, e.request(e.ownerID, http.MethodPost, "/api/projects", map[string]any{
			"title": "Example", "folder_id": folder,
		}))
	}
	var project struct{ ID string }
	create(first.ID).Want(http.StatusCreated).JSON(&project)
	response := create(first.ID).Want(http.StatusConflict)
	if !strings.Contains(response.Text(), project.ID) {
		t.Fatalf("retry should identify the existing project: %s", response.Text())
	}
	create(second.ID).Want(http.StatusCreated)
}

func TestExplicitProjectFolderCreateDoesNotRevealPrivateMatch(t *testing.T) {
	e := newEnv(t)
	Mount(chi.NewRouter(), testHandler)
	folder := e.createFolder(t, "Projects")
	create := func(user string, private bool) *testutil.Response {
		body := map[string]any{"title": "Example", "folder_id": folder.ID}
		if private {
			body["visibility"] = "private"
		}
		return testutil.Call(t, testHandler.CreateProject, e.request(user, http.MethodPost, "/api/projects", body))
	}
	create(e.ownerID, true).Want(http.StatusCreated)
	create(e.memberID, false).Want(http.StatusCreated)
}

func TestFolderMovePreservesProjectContents(t *testing.T) {
	e := newEnv(t)
	first := e.createFolder(t, "First")
	second := e.createFolder(t, "Second")
	workflow := e.fx.Insert(t, "issue_workflow", testutil.Cols{
		"workspace_id": e.workspaceID, "name": "Example workflow", "initial_status_key": "todo",
	})
	project := e.fx.Project(t, "Example", testutil.Cols{
		"folder_id": first.ID, "visibility": "private", "workflow_id": workflow,
	})
	e.fx.InsertNoID(t, "project_member", testutil.Cols{
		"workspace_id": e.workspaceID, "project_id": project, "user_id": e.ownerID,
	}, "project_id = $1", project)
	issue := e.fx.Issue(t, "Example issue", testutil.Cols{"project_id": project})
	repo := e.fx.Insert(t, "project_resource", testutil.Cols{
		"workspace_id": e.workspaceID, "project_id": project, "resource_type": "github_repo",
		"resource_ref": `{"url":"https://github.com/example/app"}`,
	})

	e.file(t, e.memberID, project, &second.ID).Want(http.StatusNotFound)
	e.file(t, e.ownerID, project, &second.ID).Want(http.StatusOK)
	e.file(t, e.ownerID, project, &second.ID).Want(http.StatusOK)

	var location, visibility, currentWorkflow string
	var hasMember, hasIssue, hasRepo bool
	err := e.fx.QueryRow(t, `SELECT folder_id, visibility, workflow_id,
    EXISTS (SELECT 1 FROM project_member WHERE project_id = p.id AND user_id = $2),
    EXISTS (SELECT 1 FROM issue WHERE project_id = p.id AND id = $3),
    EXISTS (SELECT 1 FROM project_resource WHERE project_id = p.id AND id = $4)
FROM project p WHERE p.id = $1`, project, e.ownerID, issue, repo).
		Scan(&location, &visibility, &currentWorkflow, &hasMember, &hasIssue, &hasRepo)
	if err != nil {
		t.Fatal(err)
	}
	if location != second.ID || visibility != "private" || currentWorkflow != workflow || !hasMember || !hasIssue || !hasRepo {
		t.Fatalf("after move: folder=%s visibility=%s workflow=%s member=%v issue=%v repo=%v",
			location, visibility, currentWorkflow, hasMember, hasIssue, hasRepo)
	}
}
