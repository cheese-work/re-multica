package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestProjectFolderCommands(t *testing.T) {
	const root = "22222222-2222-4222-8222-222222222222"
	const child = "33333333-3333-4333-8333-333333333333"
	const other = "44444444-4444-4444-8444-444444444444"
	folder, projects, creates, moves := "", 0, 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Workspace-ID") != "ws-1" {
			t.Errorf("missing workspace on %s", r.URL.Path)
		}
		var body map[string]any
		if r.Method == http.MethodPost {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode request: %v", err)
			}
		}
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch r.Method + " " + r.URL.Path {
		case "GET /api/project-folders":
			tree := []map[string]any{
				{"id": root, "name": "Example"},
				{"id": other, "name": "Other"},
				{"id": "other-apps", "name": "apps", "parent_id": other},
			}
			if creates != 0 {
				tree = append(tree, map[string]any{"id": child, "name": "apps", "parent_id": root})
			}
			reply(map[string]any{"folders": tree, "filed": []map[string]string{{"project_id": testProjectUUID, "folder_id": folder}}})
		case "POST /api/project-folders":
			creates++
			if body["parent_id"] != root || body["name"] != "apps" {
				t.Errorf("folder body = %v", body)
			}
			// A concurrent create wins. The CLI must read and reuse it.
			http.Error(w, "a folder with that name already exists here", http.StatusConflict)
		case "POST /api/projects":
			if body["folder_id"] != child || body["visibility"] != "private" || body["resources"] == nil {
				t.Errorf("project body = %v", body)
			}
			if projects != 0 {
				http.Error(w, "a project with this title already exists in the folder: "+testProjectUUID, http.StatusConflict)
				return
			}
			projects++
			folder = child
			reply(map[string]any{"id": testProjectUUID, "folder_id": folder})
		case "GET /api/projects/" + testProjectUUID:
			reply(map[string]any{"id": testProjectUUID, "title": "App", "visibility": "private"})
		case "POST /api/project-folders/file":
			moves++
			if body["project_id"] != testProjectUUID || body["folder_id"] != other {
				t.Errorf("move body = %v", body)
			}
			folder = other
			reply(map[string]any{"project_id": testProjectUUID, "folder_id": folder})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	t.Setenv("MULTICA_WORKSPACE_ID", "ws-1")
	t.Setenv("MULTICA_TOKEN", "test-token")

	run := func(want string, args ...string) {
		t.Helper()
		cmd := &cobra.Command{Use: "project", SilenceUsage: true, SilenceErrors: true}
		get := &cobra.Command{Use: "get ID", RunE: runProjectGet}
		get.Flags().String("output", "json", "")
		get.Flags().Bool("with-folder", false, "")
		create := &cobra.Command{Use: "create", RunE: runProjectCreate}
		registerProjectCreateFlags(create)
		update := &cobra.Command{Use: "update ID", RunE: runProjectUpdate}
		registerProjectUpdateFlags(update)
		cmd.AddCommand(create, update, get, newProjectFolderCommand())
		cmd.SetArgs(args)
		out, err := captureStdout(t, cmd.Execute)
		if strings.HasPrefix(want, "error: ") {
			if err == nil || !strings.Contains(err.Error(), strings.TrimPrefix(want, "error: ")) {
				t.Fatalf("%v: error = %v, want %s", args, err, want)
			}
		} else if err != nil || !strings.Contains(out, want) {
			t.Fatalf("%v: output = %q, err = %v, want %q", args, out, err, want)
		}
	}

	run("/Example/apps", "folder", "create", "apps", "--parent", root)
	run("/Example/apps", "folder", "create", "apps", "--parent", "/Example")
	run("/Other/apps", "folder", "list", "other-apps", "--output", "json")
	run("error: ambiguous", "create", "--title", "App", "--folder", "apps")
	run("error: not found", "update", testProjectUUID, "--folder", "missing")
	run("error: separately", "update", testProjectUUID, "--folder", "/Other", "--title", "Changed")
	create := []string{"create", "--title", "App", "--folder", "example/apps", "--visibility", "private", "--repo", "https://github.com/example/app"}
	run("/Example/apps", create...)
	run("error: already exists in the folder", create...)
	run("/Example/apps", "get", testProjectUUID, "--with-folder")
	run("/Other", "update", testProjectUUID, "--folder", other)
	run("/Other", "update", testProjectUUID, "--folder", other)
	if creates != 1 || projects != 1 || moves != 1 {
		t.Fatalf("%d folder POST(s), %d project(s), %d move(s)", creates, projects, moves)
	}
}
