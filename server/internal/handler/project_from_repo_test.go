package handler

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func cleanupRepositoryProject(t *testing.T, id string) {
	t.Helper()
	t.Cleanup(func() {
		// The private fixture deliberately has no members during the visibility test.
		dbfx.Exec(t, "UPDATE project SET visibility='workspace' WHERE id=$1 AND workspace_id=$2", id, testWorkspaceID)
		w := httptest.NewRecorder()
		testHandler.DeleteProject(w, withURLParam(newRequest("DELETE", "/api/projects/"+id, nil), "id", id))
		if w.Code >= 400 {
			t.Errorf("cleanup project: %d", w.Code)
		}
	})
}

func TestCreateProjectFromRepository(t *testing.T) {
	const url = "https://github.com/paperkite-labs/beacon-api"
	var before []byte
	dbfx.QueryRow(t, "SELECT repos FROM workspace WHERE id=$1", testWorkspaceID).Scan(&before)
	dbfx.Exec(t, "UPDATE workspace SET repos=$1 WHERE id=$2", `[{"url":"https://github.com/paperkite-labs/beacon-api"}]`, testWorkspaceID)
	defer dbfx.Exec(t, "UPDATE workspace SET repos=$1 WHERE id=$2", before, testWorkspaceID)
	submit := func(title, source string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := newRequest("POST", "/api/projects/from-repo", map[string]any{
			"title":     title,
			"resources": []any{map[string]any{"resource_type": "github_repo", "resource_ref": map[string]string{"url": source}}},
		})
		testHandler.CreateProjectFromRepo(w, req)
		return w
	}
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { results <- submit("Beacon API", url) }()
	}
	first, second := <-results, <-results
	if second.Code == 201 {
		first, second = second, first
	}
	if first.Code != 201 || second.Code != 409 {
		t.Fatalf("concurrent submits = %d and %d, want 201 and 409 (%s)", first.Code, second.Code, second.Body)
	}
	var created ProjectResponse
	if err := json.Unmarshal(first.Body.Bytes(), &created); err != nil || created.ResourceCount != 1 {
		t.Fatalf("bad create: %s", first.Body)
	}
	cleanupRepositoryProject(t, created.ID)
	if retry := submit("Renamed after response lost", url); retry.Code != 409 {
		t.Fatalf("replay = %d", retry.Code)
	}
	if denied := submit("Other", "https://github.com/elsewhere/other"); denied.Code != 403 {
		t.Fatalf("unlisted repo = %d", denied.Code)
	}
	var count int
	dbfx.QueryRow(t, "SELECT count(*) FROM project_resource WHERE workspace_id=$1 AND resource_ref->>'url'=$2", testWorkspaceID, url).Scan(&count)
	if count != 1 {
		t.Fatalf("links after retry = %d", count)
	}
	dbfx.Exec(t, "UPDATE project SET archived_at=now() WHERE id=$1", created.ID)
	replacement := submit("Beacon API", url)
	var active ProjectResponse
	if replacement.Code != 201 || json.Unmarshal(replacement.Body.Bytes(), &active) != nil || active.ID == created.ID {
		t.Fatalf("create after archive = %d, want a new project", replacement.Code)
	}
	cleanupRepositoryProject(t, active.ID)
	if retry := submit("Beacon API", url); retry.Code != 409 {
		t.Fatalf("active replacement replay = %d", retry.Code)
	}
}

func TestRepositoryProjectVisibility(t *testing.T) {
	const url = "https://github.com/paperkite-labs/wing"
	var before []byte
	dbfx.QueryRow(t, "SELECT repos FROM workspace WHERE id=$1", testWorkspaceID).Scan(&before)
	dbfx.Exec(t, "UPDATE workspace SET repos=$1 WHERE id=$2", `[{"url":"https://github.com/paperkite-labs/wing"}]`, testWorkspaceID)
	defer dbfx.Exec(t, "UPDATE workspace SET repos=$1 WHERE id=$2", before, testWorkspaceID)
	for _, title := range []string{"Hidden Wing", "Public Wing", "QA Wing"} {
		w := httptest.NewRecorder()
		testHandler.CreateProject(w, newRequest("POST", "/api/projects", map[string]any{
			"title": title, "resources": []any{
				map[string]any{"resource_type": "github_repo", "resource_ref": map[string]string{"url": "git@github.com:PAPERKITE-LABS/Wing.git", "ref": "main"}},
				map[string]any{"resource_type": "github_repo", "resource_ref": map[string]string{"url": "https://github.com/paperkite-labs/extra"}},
			},
		}))
		if w.Code != 201 {
			t.Fatal(w.Body.String())
		}
		var p ProjectResponse
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || p.ResourceCount != 2 {
			t.Fatal(w.Body.String())
		}
		cleanupRepositoryProject(t, p.ID)
		if title == "Hidden Wing" {
			dbfx.Exec(t, "UPDATE project SET visibility='private' WHERE id=$1", p.ID)
		}
	}
	w := httptest.NewRecorder()
	testHandler.RepositoryProjects(w, newRequest("GET", "/api/projects/from-repo?repo="+url, nil))
	var rows []repositoryProject
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rows) != nil {
		t.Fatal(w.Body.String())
	}
	links := 0
	for _, row := range rows {
		if row.Title == "Hidden Wing" {
			t.Fatal("private project exposed")
		}
		if row.Linked {
			links++
		}
	}
	if links != 2 {
		t.Fatalf("got %d matches, want 2", links)
	}
	w = httptest.NewRecorder()
	testHandler.RepositoryProjects(w, newRequest("GET", "/api/projects/from-repo?repo=https://github.com/another/project", nil))
	if w.Code != 403 {
		t.Fatalf("unlisted lookup = %d", w.Code)
	}
}
