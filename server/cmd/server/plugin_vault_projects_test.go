package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/service"
	dbfx "github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/plugincontract"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

func TestPluginVaultProjects(t *testing.T) {
	f := newPluginConsentFixture(t)
	ctx := t.Context()
	workspace, _ := util.ParseUUID(f.db.WorkspaceID)
	owner, _ := util.ParseUUID(f.db.UserID)
	dir := filepath.Join(f.h.PluginService.LocalDir, "vault")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := strings.NewReplacer("com.example.consent", "com.example.vault", "issues:read", "members:read").Replace(consentPluginManifest)
	for name, content := range map[string]string{plugincontract.ManifestFilename: manifest, "ui.js": "// fixture"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	published, err := f.h.PluginService.PublishLocalBundle(ctx, workspace, owner, "vault")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := f.h.PluginService.InstallPlugin(ctx, workspace, owner, published.Versions[0].ID, []string{plugincontract.ScopeMembersRead})
	if err != nil {
		t.Fatal(err)
	}
	token, err := f.h.PluginService.IssueInstallToken(ctx, installation.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherInstallation, _ := util.ParseUUID(f.installationID)
	withoutScope, err := f.h.PluginService.IssueInstallToken(ctx, otherInstallation)
	if err != nil {
		t.Fatal(err)
	}
	callback, err := f.h.PluginService.Callbacks.Issue(ctx, service.HookInvocation{
		Installation: installation,
		Hook:         plugincontract.Hook{Key: "fixture"},
		Trigger:      plugincontract.TriggerEvent,
		Actor:        service.HookActor{Type: "plugin", ID: installation.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	addProjectMember := func(workspace, project, user string) {
		f.db.InsertNoID(t, "project_member", dbfx.Cols{
			"workspace_id": workspace, "project_id": project, "user_id": user,
		}, "project_id = $1 AND user_id = $2", project, user)
	}
	private := f.db.Project(t, "Named private project", dbfx.Cols{"visibility": "private"})
	shared := f.db.Project(t, "Named workspace project", dbfx.Cols{"visibility": "workspace"})
	addProjectMember(f.db.WorkspaceID, private, f.db.UserID)
	addProjectMember(f.db.WorkspaceID, shared, f.db.UserID)
	f.db.Project(t, "Unlisted private project", dbfx.Cols{"visibility": "private"})
	f.db.Project(t, "Unlisted workspace project", dbfx.Cols{"visibility": "workspace"})
	otherWorkspace := f.db.Workspace(t, "Other", "other-"+uuid.NewString())
	otherProject := f.db.Project(t, "Named elsewhere", dbfx.Cols{"workspace_id": otherWorkspace})
	f.db.Member(t, otherWorkspace, f.db.UserID, "owner")
	addProjectMember(otherWorkspace, otherProject, f.db.UserID)

	addUser := func(role, domain string) (string, string) {
		email := uuid.NewString() + "@" + domain
		user := f.db.User(t, role, email)
		member := f.db.Member(t, f.db.WorkspaceID, user, role)
		addProjectMember(f.db.WorkspaceID, private, user)
		return user, member
	}
	admin, _ := addUser("admin", "allowed.example")
	member, _ := addUser("member", "allowed.example")
	guest, _ := addUser("guest", "allowed.example")
	denied, _ := addUser("admin", "denied.example")
	removed, removedMembership := addUser("admin", "allowed.example")
	call := func(credential, user string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/v1/members/"+user+"/vault-projects", nil)
		req.Header.Set("Authorization", "Bearer "+credential)
		req.Header.Set("X-Workspace-ID", otherWorkspace)
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}
	wantProjects := func(t *testing.T, user string, want ...string) {
		t.Helper()
		rec := call(token, user)
		var body struct {
			ProjectIDs []string `json:"project_ids"`
		}
		if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("want uncached 200, got %d: %s", rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		slices.Sort(want)
		if body.ProjectIDs == nil || !slices.Equal(body.ProjectIDs, want) {
			t.Fatalf("project_ids = %v, want %v", body.ProjectIDs, want)
		}
	}
	wantNotFound := func(t *testing.T, user string) {
		t.Helper()
		rec := call(token, user)
		var problem publicapiv1.Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || rec.Code != http.StatusNotFound ||
			problem.Code != "not_found" || problem.Detail != "member not found" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("want uniform, uncached 404, got %d: %s", rec.Code, rec.Body)
		}
	}
	auth.SetAccessAllowlist(nil)
	t.Cleanup(func() { auth.SetAccessAllowlist(nil) })
	t.Run("deleted", func(t *testing.T) {
		user, _ := addUser("admin", "allowed.example")
		wantProjects(t, user, private)
		id, err := util.ParseUUID(user)
		if err != nil {
			t.Fatal(err)
		}
		// Tombstone the account while both memberships still exist.
		if _, err := f.h.Queries.TombstoneUser(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		wantNotFound(t, user)
	})
	t.Run("disabled", func(t *testing.T) {
		// Use the existing denylist policy without copying an account identifier into the fixture.
		source, err := os.ReadFile("../../internal/auth/temporary_disabled_users.go")
		if err != nil {
			t.Fatal(err)
		}
		id := regexp.MustCompile(`[[:xdigit:]]{8}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{4}-[[:xdigit:]]{12}`).FindString(string(source))
		if !auth.IsTemporarilyDisabledUserID(id) {
			t.Fatal("expected a disabled account ID in the temporary denylist")
		}
		user := f.db.User(t, "Disabled fixture", uuid.NewString()+"@allowed.example", dbfx.Cols{"id": id})
		f.db.Member(t, f.db.WorkspaceID, user, "admin")
		f.db.InsertNoID(t, "project_member", dbfx.Cols{
			"workspace_id": f.db.WorkspaceID, "project_id": private, "user_id": user,
		}, "project_id = $1 AND user_id = $2", private, user)
		wantNotFound(t, user)
	})
	t.Run("owner_only_named_projects", func(t *testing.T) {
		wantProjects(t, f.db.UserID, private, shared)
	})
	t.Run("admin_private_project", func(t *testing.T) {
		wantProjects(t, admin, private)
	})
	t.Run("no_scope", func(t *testing.T) {
		if rec := call(withoutScope, f.db.UserID); rec.Code != http.StatusForbidden {
			t.Fatalf("got %d, want 403: %s", rec.Code, rec.Body)
		}
	})
	t.Run("callback", func(t *testing.T) {
		rec := call(callback, f.db.UserID)
		var problem publicapiv1.Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || rec.Code != http.StatusForbidden || problem.Code != "install_token_required" {
			t.Fatalf("want install_token_required (403), got %d: %s", rec.Code, rec.Body)
		}
	})

	wantProjects(t, removed, private)
	// A stale project row must not suffice after workspace removal.
	if _, err := testPool.Exec(ctx, "DELETE FROM member WHERE id = $1", removedMembership); err != nil {
		t.Fatal(err)
	}
	allowlist, err := auth.ParseAccessAllowlist("*@allowed.example", nil)
	if err != nil {
		t.Fatal(err)
	}
	auth.SetAccessAllowlist(allowlist)
	wantProjects(t, admin, private)
	if _, err := testPool.Exec(ctx, "DELETE FROM project_member WHERE project_id = $1 AND user_id = $2", private, admin); err != nil {
		t.Fatal(err)
	}
	wantProjects(t, admin)
	for name, user := range map[string]string{
		"unknown": uuid.NewString(), "removed": removed, "member": member, "guest": guest, "allowlist": denied,
	} {
		t.Run(name, func(t *testing.T) {
			wantNotFound(t, user)
		})
	}
}
