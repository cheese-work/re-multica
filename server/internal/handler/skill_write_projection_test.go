package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestSkillWritesWithoutSkillRead(t *testing.T) {
	withoutSkillRead := func(r *http.Request) *http.Request {
		r = withMemberEvalCtx(t, r, testUserID)
		member, _ := ctxMember(r.Context())
		// Keep the persisted write permissions and withhold skill.read in
		// the effective membership used for the response.
		member.Role = "test-no-skill-read"
		return r.WithContext(middleware.SetMemberContext(r.Context(), testWorkspaceID, member))
	}

	const content = "Original skill content"
	name := "skill-write-projection-" + uuid.NewString()
	req := newRequest(http.MethodPost, "/api/skills", CreateSkillRequest{
		Name:    name,
		Content: content,
		Files:   []CreateSkillFileRequest{{Path: "notes.md", Content: "original file content"}},
	})
	var created map[string]any
	testutil.Call(t, testHandler.CreateSkill, withoutSkillRead(req)).Want(http.StatusCreated).JSON(&created)
	id, ok := created["id"].(string)
	if !ok || id == "" {
		t.Fatalf("create response missing skill ID: %v", created)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM skill_version WHERE skill_id = $1`, id)
		testPool.Exec(context.Background(), testutil.DeleteSkillByID, id)
	})
	assertSkillReceipt := func(t *testing.T, body map[string]any) {
		t.Helper()
		revision, revisionOK := body["revision"].(float64)
		if body["id"] != id || !revisionOK || revision < 1 || len(body) != 2 {
			t.Errorf("want ID and revision only; got %v", body)
		}
	}
	assertSkillReceipt(t, created)

	path := "/api/skills/" + id
	update := withURLParam(newRequest(http.MethodPut, path, UpdateSkillRequest{
		Content: strPtr("Changed skill content"),
	}), "id", id)
	var updated map[string]any
	testutil.Call(t, testHandler.UpdateSkill, withoutSkillRead(update)).Want(http.StatusOK).JSON(&updated)
	assertSkillReceipt(t, updated)

	file := withURLParam(newRequest(http.MethodPut, path+"/files", CreateSkillFileRequest{
		Path: "notes.md", Content: "changed file content",
	}), "id", id)
	var savedFile map[string]any
	testutil.Call(t, testHandler.UpsertSkillFile, withoutSkillRead(file)).Want(http.StatusOK).JSON(&savedFile)
	fileID, ok := savedFile["id"].(string)
	if !ok || fileID == "" || savedFile["skill_id"] != id || len(savedFile) != 2 {
		t.Errorf("want file and skill IDs only; got %v", savedFile)
	}

	restore := skillVersionRequest(http.MethodPost, id, "1", "/restore")
	var restored map[string]any
	testutil.Call(t, testHandler.RestoreSkillVersion, withoutSkillRead(restore)).Want(http.StatusOK).JSON(&restored)
	assertSkillReceipt(t, restored)

	var full SkillWithFilesResponse
	read := withURLParam(newRequest(http.MethodGet, path, nil), "id", id)
	testutil.Call(t, testHandler.GetSkill, read).Want(http.StatusOK).JSON(&full)
	if full.Content != content || len(full.Files) != 1 || full.Files[0].Content != "original file content" {
		t.Fatalf("read after restoring version 1: %+v", full)
	}
}
