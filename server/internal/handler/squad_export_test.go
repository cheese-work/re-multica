package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func readZipMap(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	files := make(map[string]string, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", f.Name, err)
		}
		files[f.Name] = string(b)
	}
	return files
}

func TestCreateSquad_OptionalInstructionsAndHandoffMode(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	leaderID := createHandlerTestAgent(t, "squad-create-opts-leader", nil)

	w := httptest.NewRecorder()
	testHandler.CreateSquad(w, squadScopeReq("", "POST", "/api/squads", map[string]any{
		"name":         "Direct Squad",
		"description":  "Ships fast",
		"leader_id":    leaderID,
		"handoff_mode": "direct",
		"instructions": "Hand off directly between engineers.",
	}, nil))
	if w.Code != http.StatusCreated {
		t.Fatalf("CreateSquad: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp SquadResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode squad: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM squad_member WHERE squad_id = $1`, resp.ID)
		testPool.Exec(context.Background(), testutil.DeleteSquadByID, resp.ID)
	})
	if resp.HandoffMode != "direct" {
		t.Fatalf("expected handoff_mode=direct, got %q", resp.HandoffMode)
	}
	if resp.Instructions != "Hand off directly between engineers." {
		t.Fatalf("expected instructions preserved, got %q", resp.Instructions)
	}
}

func TestSquadExport_ZeroSecretsAndPermissions(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := t.Context()

	leaderID := createHandlerTestAgent(t, "export-xeon", nil)
	dbfx.Exec(t, `UPDATE agent SET instructions = $2 WHERE id = $1`, leaderID, "Lead the squad.")

	workerID := createHandlerTestAgent(t, "export-lambda", []byte(`{"mcpServers":{"internal":{"headers":{"Authorization":"Bearer topsecret"}}}}`))
	var workerRuntimeID string
	if err := testPool.QueryRow(ctx, `SELECT runtime_id::text FROM agent WHERE id = $1`, workerID).Scan(&workerRuntimeID); err != nil {
		t.Fatalf("read worker runtime_id: %v", err)
	}
	dbfx.Exec(t, `
		UPDATE agent
		SET description = $2,
		    instructions = $3,
		    custom_env = $4::jsonb,
		    conversation_starters = $5::jsonb
		WHERE id = $1
	`, workerID,
		"Principal Engineer",
		"Coordinate with [@export-xeon](mention://agent/"+leaderID+") and [@Owner](mention://member/"+testUserID+").\nKeep user prose intact: token = os.environ[\"API_TOKEN\"]\n",
		`{"SUPER_SECRET_KEY":"sk-live-do-not-leak"}`,
		`[{"label":"Review the plan","prompt":"Summarize the plan before editing."}]`,
	)

	privateWorkerID := createHandlerTestAgent(t, "export-private-db", nil)
	dbfx.Exec(t, `
		UPDATE agent
		SET instructions = $2,
		    permission_mode = 'private',
		    visibility = 'private'
		WHERE id = $1
	`, privateWorkerID, "PRIVATE_DB_PROMPT_NEVER_LEAK")
	dbfx.Exec(t, `DELETE FROM agent_invocation_target WHERE agent_id = $1`, privateWorkerID)

	wsUUID := parseUUID(testWorkspaceID)

	// Create 3 skills: local workspace skill (with Markdown reference, Python script, and YAML config),
	// external GitHub skill, and owner-only restricted skill.
	localSkill, err := testHandler.Queries.CreateSkill(ctx, db.CreateSkillParams{
		WorkspaceID: wsUUID,
		Name:        "export-local-guardrails",
		Description: "Local guardrails",
		Content:     "Check migrations with [@Owner](mention://member/" + testUserID + ").",
		Config:      []byte(`{}`),
		CreatedBy:   parseUUID(testUserID),
		Visibility:  "workspace",
		VisibleTo:   []pgtype.UUID{},
	})
	if err != nil {
		t.Fatalf("create local skill: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_skill WHERE skill_id = $1`, localSkill.ID)
		testPool.Exec(context.Background(), `DELETE FROM skill_file WHERE skill_id = $1`, localSkill.ID)
		testPool.Exec(context.Background(), testutil.DeleteSkillByID, localSkill.ID)
	})
	if _, err := testHandler.Queries.UpsertSkillFile(ctx, db.UpsertSkillFileParams{
		SkillID: localSkill.ID,
		Path:    "references/check.md",
		Content: "- Check lock order with [@Owner](mention://member/" + testUserID + ")\n",
	}); err != nil {
		t.Fatalf("upsert skill file: %v", err)
	}
	const pythonScript = "import os\n\ntoken = os.environ[\"API_TOKEN\"]\npassword = os.getenv(\"DB_PASSWORD\", \"\")\nprint(bool(token and password))\n"
	if _, err := testHandler.Queries.UpsertSkillFile(ctx, db.UpsertSkillFileParams{
		SkillID: localSkill.ID,
		Path:    "scripts/run.py",
		Content: pythonScript,
	}); err != nil {
		t.Fatalf("upsert python script: %v", err)
	}
	const yamlConfig = "database:\n  host: localhost\n  password: ${DB_PASSWORD}\n"
	if _, err := testHandler.Queries.UpsertSkillFile(ctx, db.UpsertSkillFileParams{
		SkillID: localSkill.ID,
		Path:    "config.yaml",
		Content: yamlConfig,
	}); err != nil {
		t.Fatalf("upsert yaml config: %v", err)
	}

	extSkill, err := testHandler.Queries.CreateSkill(ctx, db.CreateSkillParams{
		WorkspaceID: wsUUID,
		Name:        "export-ext-github",
		Description: "Upstream GitHub skill",
		Content:     "Upstream body",
		Config:      []byte(`{"origin":{"type":"github","source_url":"https://github.com/example/skills/tree/main/skills/demo"}}`),
		CreatedBy:   parseUUID(testUserID),
		Visibility:  "workspace",
		VisibleTo:   []pgtype.UUID{},
	})
	if err != nil {
		t.Fatalf("create external skill: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_skill WHERE skill_id = $1`, extSkill.ID)
		testPool.Exec(context.Background(), testutil.DeleteSkillByID, extSkill.ID)
	})

	restrictedSkill, err := testHandler.Queries.CreateSkill(ctx, db.CreateSkillParams{
		WorkspaceID: wsUUID,
		Name:        "export-secret-skill",
		Description: "Owner only",
		Content:     "RESTRICTED_SKILL_BODY_NEVER_LEAK",
		Config:      []byte(`{}`),
		CreatedBy:   parseUUID(testUserID),
		Visibility:  "members",
		VisibleTo:   []pgtype.UUID{},
	})
	if err != nil {
		t.Fatalf("create restricted skill: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_skill WHERE skill_id = $1`, restrictedSkill.ID)
		testPool.Exec(context.Background(), testutil.DeleteSkillByID, restrictedSkill.ID)
	})

	for _, sk := range []db.Skill{localSkill, extSkill, restrictedSkill} {
		if err := testHandler.Queries.AddAgentSkill(ctx, db.AddAgentSkillParams{
			AgentID: parseUUID(workerID),
			SkillID: sk.ID,
		}); err != nil {
			t.Fatalf("bind skill %s: %v", sk.Name, err)
		}
	}

	squad := createSquadAs(t, "", "Export Test Squad", leaderID)
	w := httptest.NewRecorder()
	testHandler.UpdateSquad(w, squadScopeReq("", "PUT", "/api/squads", map[string]any{
		"handoff_mode": "direct",
		"instructions": "Ask [@Owner](mention://member/" + testUserID + ") and hand off to [@export-lambda](mention://agent/" + workerID + ").",
	}, map[string]string{"id": squad.ID}))
	if w.Code != http.StatusOK {
		t.Fatalf("update squad: %d %s", w.Code, w.Body.String())
	}

	for _, req := range []map[string]any{
		{"member_type": "agent", "member_id": workerID, "role": "Principal Engineer"},
		{"member_type": "agent", "member_id": privateWorkerID, "role": "DB Analyst"},
		{"member_type": "member", "member_id": testUserID, "role": "Decision Maker"},
	} {
		mw := httptest.NewRecorder()
		testHandler.AddSquadMember(mw, squadScopeReq("", "POST", "/api/squads/members", req, map[string]string{"id": squad.ID}))
		if mw.Code != http.StatusCreated {
			t.Fatalf("add member %+v: %d %s", req, mw.Code, mw.Body.String())
		}
	}

	// 1. Owner export preview sees all 4 members and all 3 skills.
	pw := httptest.NewRecorder()
	testHandler.GetSquadExportPreview(pw, squadScopeReq("", "GET", "/api/squads/export-preview", nil, map[string]string{"id": squad.ID}))
	if pw.Code != http.StatusOK {
		t.Fatalf("owner preview: expected 200, got %d: %s", pw.Code, pw.Body.String())
	}
	var ownerPreview SquadExportPreviewResponse
	if err := json.NewDecoder(pw.Body).Decode(&ownerPreview); err != nil {
		t.Fatalf("decode owner preview: %v", err)
	}
	if len(ownerPreview.Members) != 4 || len(ownerPreview.Skills) != 3 {
		t.Fatalf("owner preview counts: members=%d skills=%d", len(ownerPreview.Members), len(ownerPreview.Skills))
	}

	// An explicit selection bundles only the listed agents, people and skills.
	ew := httptest.NewRecorder()
	testHandler.ExportSquad(ew, squadScopeReq("", "POST", "/api/squads/export", map[string]any{
		"include_member_keys": []string{"agent:" + leaderID, "agent:" + workerID, "member:" + testUserID},
		"include_skill_ids":   []string{uuidToString(localSkill.ID), uuidToString(extSkill.ID)},
	}, map[string]string{"id": squad.ID}))
	if ew.Code != http.StatusOK {
		t.Fatalf("selected export: expected 200, got %d: %s", ew.Code, ew.Body.String())
	}
	if ct := ew.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("expected application/zip, got %q", ct)
	}

	files := readZipMap(t, ew.Body.Bytes())
	allText := strings.Builder{}
	for k, v := range files {
		allText.WriteString(k + "\n" + v + "\n")
	}
	joined := allText.String()
	for _, secret := range []string{
		"sk-live-do-not-leak",
		"Bearer topsecret",
		"PRIVATE_DB_PROMPT_NEVER_LEAK",
		"RESTRICTED_SKILL_BODY_NEVER_LEAK",
		"export-plain-viewer@multica.test",
		workerRuntimeID,
		testWorkspaceID,
		testUserID,
		leaderID,
		workerID,
		"mention://",
	} {
		if strings.Contains(joined, secret) {
			t.Errorf("exported archive leaked %q", secret)
		}
	}

	squadMD := files["export-test-squad/SQUAD.md"]
	if !strings.Contains(squadMD, "mode: direct") ||
		!strings.Contains(squadMD, "@decision-maker") ||
		!strings.Contains(squadMD, "and hand off to @export-lambda") {
		t.Fatalf("unexpected SQUAD.md:\n%s", squadMD)
	}
	lambdaMD := files["export-test-squad/agents/export-lambda.md"]
	if !strings.Contains(lambdaMD, "./skills/export-local-guardrails") ||
		!strings.Contains(lambdaMD, "https://github.com/example/skills/tree/main/skills/demo") ||
		!strings.Contains(lambdaMD, `token = os.environ["API_TOKEN"]`) ||
		!strings.Contains(lambdaMD, "Review the plan") ||
		!strings.Contains(lambdaMD, "Summarize the plan before editing.") {
		t.Fatalf("unexpected lambda agent markdown:\n%s", lambdaMD)
	}
	bundledSkillMD, ok := files["export-test-squad/skills/export-local-guardrails/SKILL.md"]
	if !ok {
		t.Fatalf("expected bundled local skill SKILL.md in archive, got keys: %v", files)
	}
	if !strings.Contains(bundledSkillMD, "@decision-maker") {
		t.Fatalf("expected bundled SKILL.md internal mention rewritten, got:\n%s", bundledSkillMD)
	}
	checkMD := files["export-test-squad/skills/export-local-guardrails/references/check.md"]
	if !strings.Contains(checkMD, "@decision-maker") {
		t.Fatalf("expected bundled Markdown reference internal mention rewritten, got:\n%s", checkMD)
	}
	if got := files["export-test-squad/skills/export-local-guardrails/scripts/run.py"]; got != pythonScript {
		t.Fatalf("script must be exported verbatim:\nwant:\n%s\ngot:\n%s", pythonScript, got)
	}
	if got := files["export-test-squad/skills/export-local-guardrails/config.yaml"]; got != yamlConfig {
		t.Fatalf("config file must be exported verbatim:\nwant:\n%s\ngot:\n%s", yamlConfig, got)
	}
	if _, ok := files["export-test-squad/skills/export-ext-github/SKILL.md"]; ok {
		t.Fatalf("external GitHub skill should be referenced by URL, not redundantly bundled")
	}

	// A selection can omit every non-leader member or linked skill.
	filteredW := httptest.NewRecorder()
	testHandler.ExportSquad(filteredW, squadScopeReq("", "POST", "/api/squads/export", map[string]any{
		"include_member_keys": []string{"agent:" + leaderID, "agent:" + workerID},
		"include_skill_ids":   []string{uuidToString(extSkill.ID)},
	}, map[string]string{"id": squad.ID}))
	if filteredW.Code != http.StatusOK {
		t.Fatalf("filtered export: expected 200, got %d: %s", filteredW.Code, filteredW.Body.String())
	}
	filteredFiles := readZipMap(t, filteredW.Body.Bytes())
	if _, exists := filteredFiles["export-test-squad/skills/export-local-guardrails/SKILL.md"]; exists {
		t.Fatalf("excluded local skill must not appear in filtered export")
	}

	t.Run("setup read capabilities", func(t *testing.T) {
		// Inject the effective setup role while the fixture owner can
		// export the squad. This isolates projection from the export gate.
		request := func(method, path string, body any) *http.Request {
			r := squadScopeReq("", method, path, body, map[string]string{"id": squad.ID})
			r = withMemberEvalCtx(t, r, testUserID)
			member, _ := ctxMember(r.Context())
			member.Role = "test-no-setup-read"
			return r.WithContext(middleware.SetMemberContext(r.Context(), testWorkspaceID, member))
		}

		var preview SquadExportPreviewResponse
		testutil.Call(t, testHandler.GetSquadExportPreview, request("GET", "/api/squads/export-preview", nil)).
			Want(http.StatusOK).JSON(&preview)
		if len(preview.Members) != len(ownerPreview.Members) || preview.Skills == nil || len(preview.Skills) != 0 {
			t.Fatal("preview should retain members and return an empty skills list")
		}
		for _, member := range preview.Members {
			if member.SkillIDs == nil || len(member.SkillIDs) != 0 {
				t.Fatal("preview should return an empty skills list for each member")
			}
		}

		archive := httptest.NewRecorder()
		testHandler.ExportSquad(archive, request("POST", "/api/squads/export", nil))
		if archive.Code != http.StatusOK {
			t.Fatalf("archive status = %d, want 200", archive.Code)
		}
		files := readZipMap(t, archive.Body.Bytes())
		squadMD := files["export-test-squad/SQUAD.md"]
		if !strings.Contains(squadMD, "mode: direct") || strings.Contains(squadMD, "and hand off to @export-lambda") {
			t.Fatal("archive should retain the handoff mode and omit squad instructions")
		}
		leaderMD := files["export-test-squad/agents/export-xeon.md"]
		if leaderMD == "" || strings.Contains(leaderMD, "Lead the squad.") {
			t.Fatal("archive should retain the leader and omit its instructions")
		}
		workerMD := files["export-test-squad/agents/export-lambda.md"]
		if !strings.Contains(workerMD, "Principal Engineer") ||
			strings.Contains(workerMD, "Keep user prose intact") ||
			strings.Contains(workerMD, "Review the plan") ||
			strings.Contains(workerMD, "Summarize the plan before editing.") {
			t.Fatal("archive should retain the worker role and omit its instructions and conversation starters")
		}
		for path, contents := range files {
			if strings.Contains(path, "/skills/") || strings.Contains(contents, "skills/demo") {
				t.Fatal("archive should omit bundled skills and external skill links")
			}
		}

		testutil.Call(t, testHandler.ExportSquad, request("POST", "/api/squads/export", map[string]any{
			"include_skill_ids": []string{uuidToString(localSkill.ID)},
		})).Want(http.StatusForbidden)
	})
}
