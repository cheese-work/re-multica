package projectfolder

import (
	"net/http"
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
