package handler

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func TestIssueMetadataPointerPolicy(t *testing.T) {
	issueID := createMetadataTestIssue(t, "Pointer metadata")
	flags := featureflag.NewStaticProvider()
	h := *testHandler
	h.FeatureFlags = featureflag.NewService(flags)
	flags.Set(featureflags.IssueMetadataPointers, featureflag.Rule{
		AllowBy: "workspace_id",
		Allow:   []string{testWorkspaceID},
	})

	call := func(method, key string, value any) *httptest.ResponseRecorder {
		t.Helper()
		var body map[string]any
		if method == "PUT" {
			body = map[string]any{"value": value}
		}
		r := newRequest(method, "/api/issues/"+issueID+"/metadata", body)
		r = withURLParams(r, "id", issueID, "key", key)
		r = r.WithContext(featureflag.WithEvalContext(r.Context(), featureflag.EvalContext{WorkspaceID: testWorkspaceID}))
		w := httptest.NewRecorder()
		switch method {
		case "PUT":
			h.SetIssueMetadataKey(w, r)
		case "DELETE":
			h.DeleteIssueMetadataKey(w, r)
		default:
			h.ListIssueMetadata(w, r)
		}
		return w
	}

	pointer := "https://github.com/org/repo/pull/42"
	valid := map[string]any{
		"pr_url": pointer, "head_sha": strings.Repeat("a", 40), "base_sha": strings.Repeat("b", 40),
		"review_verdict": "PASS", "worker_id": testUserID, "reviewer_id": testWorkspaceID, "tier": 2,
	}
	for key, value := range valid {
		if w := call("PUT", key, value); w.Code != http.StatusOK {
			t.Fatalf("set %s: expected 200, got %d: %s", key, w.Code, w.Body)
		}
	}
	before := call("GET", "", nil).Body.String()
	row := readMetadataRowState(t, issueID)
	encoded, _ := json.Marshal(map[string]any{"metadata": valid})
	if before != string(encoded)+"\n" {
		t.Fatalf("readback = %s, want %s", before, encoded)
	}
	for _, c := range []struct {
		key   string
		value any
	}{
		{"plan", "legacy prose"},
		{"pr_url", "https://github.com/org/repo/issues/42"},
		{"head_sha", "abcd"},
		{"review_verdict", "passed after review"},
		{"worker_id", "unknown"},
		{"tier", 3},
		{"tier", "2"},
		{"pr_url", "https://example.test/" + strings.Repeat("界", 200) + "/repo/pull/1"},
	} {
		w := call("PUT", c.key, c.value)
		if w.Code != http.StatusBadRequest {
			t.Errorf("put %s: expected 400, got %d: %s", c.key, w.Code, w.Body)
		}
	}
	if after := call("GET", "", nil).Body.String(); before != after {
		t.Fatalf("rejections changed metadata: %s", after)
	}
	if after := readMetadataRowState(t, issueID); after != row {
		t.Fatal("rejection mutated the issue row")
	}

	// Turning off the rule restores the legacy writer. Turning it back on
	// preserves the old value and permits explicit cleanup.
	flags.Set(featureflags.IssueMetadataPointers, featureflag.Rule{Default: false})
	if w := call("PUT", "plan", strings.Repeat("<", 350)); w.Code != http.StatusOK {
		t.Fatalf("legacy write: %d: %s", w.Code, w.Body)
	}
	flags.Set(featureflags.IssueMetadataPointers, featureflag.Rule{Default: true})
	if w := call("PUT", "review_verdict", "CHANGES NEEDED"); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "2048") {
		t.Fatalf("legacy size overflow: got %d: %s", w.Code, w.Body)
	}
	if w := call("DELETE", "plan", nil); w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"plan"`) {
		t.Fatalf("legacy cleanup: %d: %s", w.Code, w.Body)
	}
	if w := call("PUT", "review_verdict", "CHANGES NEEDED"); w.Code != http.StatusOK {
		t.Fatalf("write after cleanup: %d: %s", w.Code, w.Body)
	}
}

func TestIssueMetadataPointerPolicyRechecksConcurrentWrites(t *testing.T) {
	issueID := createMetadataTestIssue(t, "Pointer metadata concurrent writes")
	ctx := t.Context()
	tx, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	holderPID := holderBackendPID(t, ctx, tx)
	value, _ := json.Marshal(strings.Repeat("é", 1100))
	if _, err := db.New(tx).SetIssueMetadataKey(ctx, db.SetIssueMetadataKeyParams{
		ID: parseUUID(issueID), WorkspaceID: parseUUID(testWorkspaceID), Key: "plan", Value: value,
	}); err != nil {
		t.Fatal(err)
	}

	flags := featureflag.NewStaticProvider()
	flags.Set(featureflags.IssueMetadataPointers, featureflag.Rule{Default: true})
	h := *testHandler
	h.FeatureFlags = featureflag.NewService(flags)
	req := mutationRequest(http.MethodPut, issueID, "head_sha", map[string]any{"value": strings.Repeat("a", 40)})
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		h.SetIssueMetadataKey(w, req)
		response <- w
	}()
	if !waitForWaiterBlockedBy(t, holderPID, 30*time.Second) {
		t.Fatal("pointer write did not wait for the issue lock")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if w := <-response; w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "2048") {
		t.Fatalf("write behind a concurrent legacy write: %d: %s", w.Code, w.Body)
	}
	var out metadataMutationResponse
	testutil.Call(t, h.ListIssueMetadata, withURLParam(newRequest(http.MethodGet, "/api/issues/"+issueID+"/metadata", nil), "id", issueID)).
		Want(http.StatusOK).JSON(&out)
	if len(out.Metadata) != 1 || out.Metadata["plan"] != strings.Repeat("é", 1100) {
		t.Fatal("the committed legacy metadata was modified")
	}
}

func TestIssueMetadataPointerURLUnicodeLimit(t *testing.T) {
	const prefix, suffix = "https://example.test/", "/repo/pull/1"
	for _, points := range []int{200, 201} {
		value, err := json.Marshal(prefix + strings.Repeat("界", points-len(prefix)-len(suffix)) + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if got := isIssueMetadataPointer("pr_url", value); got != (points == 200) {
			t.Errorf("pr_url of %d code points accepted = %v", points, got)
		}
	}
}

func TestIssueMetadataPointerPolicyWorkspaceScope(t *testing.T) {
	foreign := dbfx.Workspace(t, "Other metadata workspace", "other-metadata-workspace")
	dbfx.Member(t, foreign, testUserID, "member")
	protected := createMetadataTestIssue(t, "Protected metadata")
	legacy := dbfx.Issue(t, "Legacy metadata", testutil.Cols{"workspace_id": foreign})
	flags := featureflag.NewStaticProvider()
	flags.Set(featureflags.IssueMetadataPointers, featureflag.Rule{
		AllowBy: "workspace_id", Allow: []string{testWorkspaceID},
	})
	h := *testHandler
	h.FeatureFlags = featureflag.NewService(flags)
	handler := middleware.RequireWorkspaceMember(h.Queries)(http.HandlerFunc(h.SetIssueMetadataKey))

	for _, c := range []struct {
		ws, issue string
		status    int
	}{
		{testWorkspaceID, protected, http.StatusBadRequest},
		{foreign, legacy, http.StatusOK},
		{foreign, protected, http.StatusNotFound},
	} {
		req := mutationRequest(http.MethodPut, c.issue, "notes", map[string]any{"value": "legacy plan"})
		req.Header.Set("X-Workspace-ID", c.ws)
		testutil.Call(t, handler.ServeHTTP, req).Want(c.status)
	}
}

func TestIssueMetadataPointerPolicyArchiveAndRestore(t *testing.T) {
	issueID := createMetadataTestIssue(t, "Archive legacy metadata")
	flags := featureflag.NewStaticProvider()
	h := *testHandler
	h.FeatureFlags = featureflag.NewService(flags)
	h.Storage = &mockStorage{}

	set := func(key string, value any) *testutil.Response {
		t.Helper()
		return testutil.Call(t, h.SetIssueMetadataKey, mutationRequest(http.MethodPut, issueID, key, map[string]any{"value": value}))
	}
	list := func() map[string]json.RawMessage {
		t.Helper()
		var out struct{ Metadata map[string]json.RawMessage }
		testutil.Call(t, h.ListIssueMetadata, withURLParam(newRequest(http.MethodGet, "/api/issues/"+issueID+"/metadata", nil), "id", issueID)).
			Want(http.StatusOK).JSON(&out)
		return out.Metadata
	}
	set("plan", strings.Repeat("legacy plan <&> 界"+"\n", 150)).Want(http.StatusOK)
	legacy := list()
	archive, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", "legacy-metadata.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write(archive); err != nil {
		t.Fatal(err)
	}
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/upload-file", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("X-User-ID", testUserID)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	var upload AttachmentResponse
	testutil.Call(t, h.UploadFile, req).Want(http.StatusOK).JSON(&upload)
	var receipt CommentResponse
	createCommentWithAttachment(t, &h, issueID, upload.ID).Want(http.StatusCreated).JSON(&receipt)
	if len(receipt.Attachments) != 1 || receipt.Attachments[0].ID != upload.ID ||
		receipt.Attachments[0].IssueID == nil || *receipt.Attachments[0].IssueID != issueID {
		t.Fatal("archive receipt does not identify the source issue and uploaded attachment")
	}

	preview, w := newPreviewRequest(t, upload.ID, testWorkspaceID)
	h.GetAttachmentContent(w, preview)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), archive) {
		t.Fatalf("archive readback failed: %d", w.Code)
	}
	denied, wDenied := newPreviewRequest(t, upload.ID, "00000000-0000-0000-0000-000000000099")
	h.GetAttachmentContent(wDenied, denied)
	if wDenied.Code != http.StatusNotFound {
		t.Fatalf("archive accessible in a foreign workspace: %d", wDenied.Code)
	}

	flags.Set(featureflags.IssueMetadataPointers, featureflag.Rule{Default: true})
	testutil.Call(t, h.DeleteIssueMetadataKey, mutationRequest(http.MethodDelete, issueID, "plan", nil)).Want(http.StatusOK)
	set("tier", 2).Want(http.StatusOK)

	// Roll back scope and replay only the original archived field.
	flags.Set(featureflags.IssueMetadataPointers, featureflag.Rule{Default: false})
	var restored map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &restored); err != nil {
		t.Fatal(err)
	}
	set("plan", restored["plan"]).Want(http.StatusOK)
	got := list()
	if !bytes.Equal(got["plan"], legacy["plan"]) || string(got["tier"]) != "2" {
		t.Fatal("restore lost or changed an issue metadata value")
	}
}
