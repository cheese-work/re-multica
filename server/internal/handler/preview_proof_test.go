package handler

import (
	"bytes"
	"context"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestPreviewProofQuickTimeUpload(t *testing.T) {
	issue, _, proof := proofFixtureForTest(t, "open")
	original := testHandler.Storage
	testHandler.Storage = &mockStorage{}
	t.Cleanup(func() { testHandler.Storage = original })
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "recording.MOV")
	if err != nil {
		t.Fatal(err)
	}
	// QuickTime's ftyp brand is not recognized by Go's HTTP sniffer.
	clip := []byte("\x00\x00\x00\x18ftypqt  \x00\x00\x00\x00qt  \x00\x00\x00\x00")
	if _, err := part.Write(clip); err != nil {
		t.Fatal(err)
	}
	if err := form.WriteField("issue_id", issue); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/upload-file", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("X-User-ID", testUserID)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	var attachment AttachmentResponse
	testutil.Call(t, testHandler.UploadFile, req).Want(http.StatusOK).JSON(&attachment)
	t.Cleanup(func() { testPool.Exec(context.Background(), `DELETE FROM attachment WHERE id = $1`, attachment.ID) })
	proof["attachment_ids"] = []string{attachment.ID}
	addProofForTest(t, issue, proof).Want(http.StatusCreated)
	if attachment.ContentType != "video/quicktime" {
		t.Fatalf("QuickTime content type = %q", attachment.ContentType)
	}
}

// Preview proofs (RC-342 stage 3a) record that someone operated a preview of a
// linked pull request at its current head. They are records only.

func proofAttachmentForTest(t *testing.T, issueID, contentType string) string {
	t.Helper()
	var id string
	dbfx.QueryRow(t, `INSERT INTO attachment (workspace_id, issue_id, uploader_type, uploader_id, filename, url, content_type, size_bytes)
		VALUES ($1, $2, 'member', $3, 'proof', 'https://files.example.test/proof', $4, 1) RETURNING id`,
		testWorkspaceID, issueID, testUserID, contentType).Scan(&id)
	t.Cleanup(func() { testPool.Exec(context.Background(), `DELETE FROM attachment WHERE id = $1`, id) })
	return id
}

func proofFixtureForTest(t *testing.T, state string) (issue, prURL string, body map[string]any) {
	t.Helper()
	issue = dbfx.Issue(t, "preview proof", testutil.Cols{"status": "in_progress"})
	linkCandidatePRForTest(t, issue, state, "", "")
	dbfx.QueryRow(t, `SELECT pr.html_url FROM github_pull_request pr
		JOIN issue_pull_request ipr ON ipr.pull_request_id = pr.id WHERE ipr.issue_id = $1`, issue).Scan(&prURL)
	t.Cleanup(func() { testPool.Exec(context.Background(), `DELETE FROM preview_proof WHERE issue_id = $1`, issue) })
	return issue, prURL, map[string]any{
		"pull_request": prURL, "head_sha": gateTestHead, "preview_url": "https://preview.example.test/1",
		"steps":          []map[string]any{{"action": "click Save", "expected": "toast", "observed": "toast", "passed": true}},
		"attachment_ids": []string{proofAttachmentForTest(t, issue, "video/webm")},
	}
}

func addProofForTest(t *testing.T, issue string, body any, headers ...string) *testutil.Response {
	t.Helper()
	req := withURLParam(newRequest(http.MethodPost, "/api/issues/"+issue+"/preview-proofs", body), "id", issue)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	return testutil.Call(t, testHandler.CreatePreviewProof, req)
}

func proofsForTest(t *testing.T, issue string) []PreviewProofResponse {
	t.Helper()
	var out struct {
		PreviewProofs []PreviewProofResponse `json:"preview_proofs"`
	}
	req := withURLParam(newRequest(http.MethodGet, "/api/issues/"+issue+"/preview-proofs", nil), "id", issue)
	testutil.Call(t, testHandler.ListPreviewProofs, req).Want(http.StatusOK).JSON(&out)
	return out.PreviewProofs
}

func TestPreviewProofWriteAndReadBack(t *testing.T) {
	issue, prURL, body := proofFixtureForTest(t, "draft")
	// A failed step is recorded; what it means is the gate's decision.
	body["steps"] = []map[string]any{{"action": "click Save", "expected": "toast", "observed": "nothing", "passed": false}}
	addProofForTest(t, issue, body).Want(http.StatusCreated)

	got := proofsForTest(t, issue)
	if len(got) != 1 {
		t.Fatalf("proofs = %d, want 1", len(got))
	}
	p := got[0]
	if p.PullRequestURL != prURL || p.HeadSHA != gateTestHead || p.PreviewURL != "https://preview.example.test/1" ||
		len(p.Steps) != 1 || p.Steps[0].Passed == nil || *p.Steps[0].Passed || p.Steps[0].Observed != "nothing" ||
		len(p.AttachmentIDs) != 1 || p.WriterType != "member" || p.WriterID != testUserID || p.TaskID != nil || p.CreatedAt == "" {
		t.Fatalf("read back %+v", p)
	}
}

func TestPreviewProofSelfHostedPullRequest(t *testing.T) {
	issue := dbfx.Issue(t, "preview proof vcs", testutil.Cols{"status": "in_progress"})
	linkVCSCandidateForTest(t, issue, gateTestHead)
	t.Cleanup(func() { testPool.Exec(context.Background(), `DELETE FROM preview_proof WHERE issue_id = $1`, issue) })
	_, _, body := proofFixtureForTest(t, "open")
	body["pull_request"] = "https://git.example.test/acme/vcs/pulls/7"
	body["attachment_ids"] = []string{proofAttachmentForTest(t, issue, "video/mp4")}
	addProofForTest(t, issue, body).Want(http.StatusCreated)
}

func TestPreviewProofRefusals(t *testing.T) {
	issue, _, valid := proofFixtureForTest(t, "open")
	_, otherPR, other := proofFixtureForTest(t, "open")
	mergedIssue, _, merged := proofFixtureForTest(t, "merged")
	closedIssue, _, closed := proofFixtureForTest(t, "closed")
	image := proofAttachmentForTest(t, issue, "image/png")
	foreign := other["attachment_ids"].([]string)[0]
	video := valid["attachment_ids"].([]string)[0]
	step := map[string]any{"action": "a", "expected": "b", "observed": "c", "passed": true}

	for name, change := range map[string]map[string]any{
		"pull request linked to another issue": {"pull_request": otherPR},
		"stale head":                           {"head_sha": "2222222222222222222222222222222222222222"},
		"no head":                              {"head_sha": ""},
		"no steps":                             {"steps": []map[string]any{}},
		"step without a result":                {"steps": []map[string]any{{"action": "a", "expected": "b", "observed": "c"}}},
		"step without an observation":          {"steps": []map[string]any{{"action": "a", "expected": "b", "passed": true}}},
		"no preview url":                       {"preview_url": ""},
		"preview url is not web":               {"preview_url": "file:///tmp/x"},
		"no attachment":                        {"attachment_ids": []string{}},
		"screenshot only":                      {"attachment_ids": []string{image}},
		"attachment of another issue":          {"attachment_ids": []string{video, foreign}},
		"unknown attachment":                   {"attachment_ids": []string{video, "00000000-0000-0000-0000-000000000001"}},
		"forged writer":                        {"writer_type": "agent", "writer_id": testUserID},
		"forged time":                          {"created_at": "2000-01-01T00:00:00Z"},
		"complete step":                        {"steps": []map[string]any{step}, "task_id": testUserID},
	} {
		t.Run(name, func(t *testing.T) {
			body := maps.Clone(valid)
			maps.Copy(body, change)
			if resp := addProofForTest(t, issue, body); resp.Code/100 != 4 {
				t.Fatalf("status = %d, want a refusal: %s", resp.Code, resp.Body)
			}
		})
	}
	if resp := addProofForTest(t, mergedIssue, merged); resp.Code/100 != 4 {
		t.Fatalf("merged pull request: status = %d", resp.Code)
	}
	if resp := addProofForTest(t, closedIssue, closed); resp.Code/100 != 4 {
		t.Fatalf("closed pull request: status = %d", resp.Code)
	}
	if n := len(proofsForTest(t, issue)); n != 0 {
		t.Fatalf("refused writes stored %d proofs", n)
	}
	// The same body with no change is accepted, so each refusal is its change's.
	addProofForTest(t, issue, valid).Want(http.StatusCreated)
}

func TestPreviewProofWriterComesFromTheServer(t *testing.T) {
	issue, _, body := proofFixtureForTest(t, "open")
	agent := createHandlerTestAgent(t, "proof writer "+workflowTestSuffix(), nil)
	task := createHandlerTestTaskForAgentOnIssue(t, agent, issue)

	// An agent ID header without its task is not an agent identity.
	addProofForTest(t, issue, body, "X-Agent-ID", agent).Want(http.StatusCreated)
	addProofForTest(t, issue, body, "X-Actor-Source", "task_token", "X-Agent-ID", agent, "X-Task-ID", task).Want(http.StatusCreated)

	got := proofsForTest(t, issue)
	if len(got) != 2 || got[0].WriterType != "member" || got[0].WriterID != testUserID || got[0].TaskID != nil {
		t.Fatalf("header-only proof = %+v", got)
	}
	if got[1].WriterType != "agent" || got[1].WriterID != agent || got[1].TaskID == nil || *got[1].TaskID != task {
		t.Fatalf("agent proof = %+v", got[1])
	}
}

func TestPreviewProofsGoWithTheirIssue(t *testing.T) {
	issue, _, body := proofFixtureForTest(t, "open")
	addProofForTest(t, issue, body).Want(http.StatusCreated)
	testutil.Call(t, testHandler.DeleteIssue, withURLParam(newRequest(http.MethodDelete, "/api/issues/"+issue, nil), "id", issue)).Want(http.StatusNoContent)
	var n int
	dbfx.QueryRow(t, `SELECT count(*) FROM preview_proof WHERE issue_id = $1`, issue).Scan(&n)
	if n != 0 {
		t.Fatalf("%d proofs outlived their issue", n)
	}
}
