package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestExistingSkillIdentityByNameReturnsIDAndName(t *testing.T) {
	namePrefix := "duplicate-import-identity"
	name := namePrefix + "-" + t.Name()
	skillID := insertHandlerTestSkill(t, namePrefix, "# Duplicate import identity")

	existing, ok, err := testHandler.existingSkillIdentityByName(context.Background(), parseUUID(testWorkspaceID), name)
	if err != nil {
		t.Fatalf("existingSkillIdentityByName: %v", err)
	}
	if !ok {
		t.Fatal("expected existing skill identity to be found")
	}
	if existing.ID != skillID || existing.Name != name {
		t.Fatalf("existing skill = %#v, want id %s name %s", existing, skillID, name)
	}
}

func TestWriteSkillImportDuplicateConflictIncludesExistingSkill(t *testing.T) {
	w := httptest.NewRecorder()
	writeSkillImportDuplicateConflict(w, ExistingSkillIdentity{ID: "skill-123", Name: "review-helper"})

	if w.Code != 409 {
		t.Fatalf("status = %d, want 409: %s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["error"] != "a skill with this name already exists" {
		t.Fatalf("error = %v", body["error"])
	}
	existing, ok := body["existing_skill"].(map[string]any)
	if !ok {
		t.Fatalf("existing_skill missing or wrong type: %#v", body["existing_skill"])
	}
	if existing["id"] != "skill-123" || existing["name"] != "review-helper" {
		t.Fatalf("existing_skill = %#v", existing)
	}
}

func withMockClawHubImport(t *testing.T, skillName string) string {
	t.Helper()
	slug := "review-helper"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/skills/" + slug:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"skill": map[string]any{
					"slug":        slug,
					"displayName": skillName,
					"summary":     "Imported test skill",
					"tags":        map[string]string{"latest": "1.0.0"},
				},
			})
		case "/api/v1/skills/" + slug + "/versions/1.0.0":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": map[string]any{
					"version": "1.0.0",
					"files": []map[string]any{
						{"path": "SKILL.md", "size": 16},
					},
				},
			})
		case "/api/v1/skills/" + slug + "/file":
			_, _ = w.Write([]byte("# Imported\n"))
		default:
			t.Fatalf("unexpected ClawHub path: %s", r.URL.String())
		}
	}))
	prev := clawHubAPIBase
	clawHubAPIBase = srv.URL + "/api/v1"
	t.Cleanup(func() {
		clawHubAPIBase = prev
		srv.Close()
	})
	return "https://clawhub.ai/acme/" + slug
}

func TestImportSkillOnConflictSkipReturnsStructuredResult(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("handler test DB not configured")
	}
	namePrefix := "url-import-skip"
	skillName := namePrefix + "-" + t.Name()
	existingID := insertHandlerTestSkill(t, namePrefix, "# Existing")
	importURL := withMockClawHubImport(t, skillName)

	w := httptest.NewRecorder()
	req := newRequestAsUser(testUserID, http.MethodPost, "/api/skills/import", map[string]any{
		"url":         importURL,
		"on_conflict": "skip",
	})
	testHandler.ImportSkill(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var body SkillImportResult
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Status != "skipped" {
		t.Fatalf("status = %q", body.Status)
	}
	if body.ExistingSkill == nil || body.ExistingSkill.ID != existingID || body.ExistingSkill.Name != skillName {
		t.Fatalf("existing_skill = %#v", body.ExistingSkill)
	}
}

func TestImportSkillOnConflictRenameCreatesSuffixedSkill(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("handler test DB not configured")
	}
	namePrefix := "url-import-rename"
	skillName := namePrefix + "-" + t.Name()
	insertHandlerTestSkill(t, namePrefix, "# Existing")
	importURL := withMockClawHubImport(t, skillName)

	w := httptest.NewRecorder()
	req := newRequestAsUser(testUserID, http.MethodPost, "/api/skills/import", map[string]any{
		"url":         importURL,
		"on_conflict": "rename",
	})
	testHandler.ImportSkill(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201: %s", w.Code, w.Body.String())
	}
	var body SkillImportResult
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Status != "created" || body.Skill == nil {
		t.Fatalf("body = %#v", body)
	}
	if body.Skill.Name != skillName+"-2" {
		t.Fatalf("created skill name = %q, want %q", body.Skill.Name, skillName+"-2")
	}
}

func TestSkillImportWriteProjection(t *testing.T) {
	user := skillAccessMember(t, "import-receipt")
	const name = "skill-import-projection"
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), testutil.DeleteSkillsWhere("workspace_id = $1 AND name IN ($2, $3, $4)"), testWorkspaceID, name, name+"-2", name+"-url")
	})
	projected := func(req *http.Request) *http.Request {
		req = withMemberEvalCtx(t, req, user)
		member, _ := ctxMember(req.Context())
		member.Role = "test-no-skill-read"
		return req.WithContext(middleware.SetMemberContext(req.Context(), testWorkspaceID, member))
	}
	archive := buildTestZip(t, map[string]string{
		name + "/SKILL.md":     skillMdWithName(name, "Imported summary"),
		name + "/reference.md": "Imported reference",
	})
	importArchive := func(t *testing.T, strategy string, status int) map[string]any {
		t.Helper()
		req := projected(newSkillArchiveImportRequest(user, archive, name+".zip", strategy))
		var body map[string]any
		testutil.Call(t, testHandler.ImportSkill, req).Want(status).JSON(&body)
		return body
	}
	wantReceipt := func(t *testing.T, value any) string {
		t.Helper()
		receipt, _ := value.(map[string]any)
		id, _ := receipt["id"].(string)
		revision, _ := receipt["revision"].(float64)
		if len(receipt) != 2 || id == "" || revision < 1 {
			t.Fatalf("expected id and revision, got %v", value)
		}
		return id
	}
	var createdID string
	t.Run("archive create", func(t *testing.T) {
		body := importArchive(t, "fail", http.StatusCreated)
		createdID = wantReceipt(t, body["skill"])
		if body["status"] != "created" {
			t.Fatalf("import status = %v, want created", body["status"])
		}
	})
	t.Run("archive overwrite", func(t *testing.T) {
		body := importArchive(t, "overwrite", http.StatusOK)
		if id := wantReceipt(t, body["skill"]); id != createdID || body["status"] != "updated" || body["existing_skill"] != nil {
			t.Fatalf("unexpected overwrite response: %v", body)
		}
	})
	t.Run("archive duplicate", func(t *testing.T) {
		for _, strategy := range []string{"fail", "skip"} {
			status := http.StatusConflict
			if strategy == "skip" {
				status = http.StatusOK
			}
			body := importArchive(t, strategy, status)
			if body["reason"] == nil || body["existing_skill"] != nil {
				t.Fatalf("%s: unexpected duplicate response: %v", strategy, body)
			}
		}
	})
	t.Run("archive rename", func(t *testing.T) {
		body := importArchive(t, "rename", http.StatusCreated)
		if id := wantReceipt(t, body["skill"]); id == createdID || body["existing_skill"] != nil {
			t.Fatalf("unexpected rename response: %v", body)
		}
	})
	t.Run("url create and duplicate", func(t *testing.T) {
		url := withMockClawHubImport(t, name+"-url")
		request := func() *http.Request {
			return projected(newRequestAs(user, http.MethodPost, "/api/skills/import", map[string]any{"url": url}))
		}
		var body map[string]any
		testutil.Call(t, testHandler.ImportSkill, request()).Want(http.StatusCreated).JSON(&body)
		id := wantReceipt(t, body)
		req := withURLParam(newRequestAs(user, http.MethodGet, "/api/skills/"+id, nil), "id", id)
		var skill SkillWithFilesResponse
		testutil.Call(t, testHandler.GetSkill, req).Want(http.StatusOK).JSON(&skill)
		if skill.Content == "" || skill.Name != name+"-url" {
			t.Fatalf("import did not preserve skill details: %+v", skill)
		}
		var conflict map[string]any
		testutil.Call(t, testHandler.ImportSkill, request()).Want(http.StatusConflict).JSON(&conflict)
		if conflict["error"] == nil || conflict["existing_skill"] != nil {
			t.Fatalf("unexpected legacy duplicate response: %v", conflict)
		}
	})
}
