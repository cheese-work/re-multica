package handler

import (
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/testutil"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Uses the shipping CLI transport, actual handlers and PostgreSQL. This harness
// supplies authenticated fixture identities; production authentication is not stubbed into a PASS claim.
func TestProjectDocCLIHTTPRoundTrip(t *testing.T) {
	withFeatureFlag(t, testHandler, "docs_project_scope", true)
	ws := dbfx.Workspace(t, "HTTP replay", "doc-http-"+uuid.NewString())
	alice := dbfx.User(t, "Alice", uuid.NewString()+"@example.test")
	bob := dbfx.User(t, "Bob", uuid.NewString()+"@example.test")
	dbfx.Member(t, ws, alice, "member")
	dbfx.Member(t, ws, bob, "owner")
	project := dbfx.Project(t, "HTTP project", testutil.Cols{"workspace_id": ws, "visibility": "private"})
	dbfx.Exec(t, "INSERT INTO project_member(workspace_id,project_id,user_id) VALUES ($1,$2,$3)", ws, project, alice)
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if user != alice && user != bob {
				w.WriteHeader(401)
				return
			}
			r.Header.Set("X-User-ID", user)
			next.ServeHTTP(w, r)
		})
	})
	router.Post("/api/docs", testHandler.CreateDoc)
	router.Get("/api/docs", testHandler.ListDocTree)
	router.Get("/api/docs/search", testHandler.SearchDocs)
	router.Get("/api/docs/{id}", testHandler.GetDoc)
	router.Post("/api/docs/{id}/move", testHandler.MoveDoc)
	router.Post("/api/upload-file", testHandler.UploadFile)
	server := httptest.NewServer(router)
	defer server.Close()
	a, b := cli.NewAPIClient(server.URL, ws, alice), cli.NewAPIClient(server.URL, ws, bob)
	var doc DocResponse
	if err := a.PostJSON(t.Context(), "/api/docs", map[string]any{"title": "HTTP canary", "content": "CLI project canary", "visibility": "project", "project_id": project}, &doc); err != nil {
		t.Fatal(err)
	}
	var fetched DocResponse
	if err := a.GetJSON(t.Context(), "/api/docs/"+doc.ID, &fetched); err != nil || fetched.ProjectID == nil || *fetched.ProjectID != project {
		t.Fatalf("round trip: %+v %v", fetched, err)
	}
	var denied *cli.HTTPError
	if err := b.GetJSON(t.Context(), "/api/docs/"+doc.ID, &fetched); !errors.As(err, &denied) || denied.StatusCode != 404 {
		t.Fatalf("hidden owner read: %v", err)
	}
	var tree struct {
		Docs    []DocSummaryResponse
		Folders []DocFolderResponse
	}
	if err := b.GetJSON(t.Context(), "/api/docs?project_id="+project, &tree); err != nil || len(tree.Docs) != 0 || len(tree.Folders) != 0 {
		t.Fatalf("hidden tree: %+v %v", tree, err)
	}
	if err := a.PostJSON(t.Context(), "/api/docs/"+doc.ID+"/move", map[string]any{"visibility": "workspace"}, &fetched); err != nil {
		t.Fatal(err)
	}
	if err := b.GetJSON(t.Context(), "/api/docs/"+doc.ID, &fetched); err != nil || fetched.Visibility != "workspace" {
		t.Fatalf("explicit publication: %+v %v", fetched, err)
	}
}
