package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/realtime"
	"github.com/multica-ai/multica/server/internal/storage"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func migrationPDF() []byte {
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
	}
	var body bytes.Buffer
	body.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for i, object := range objects {
		offsets[i] = body.Len()
		fmt.Fprintf(&body, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := body.Len()
	body.WriteString("xref\n0 4\n0000000000 65535 f \n")
	for _, offset := range offsets {
		fmt.Fprintf(&body, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&body, "trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return body.Bytes()
}

func TestS3MigrationDisablesLocalFallback(t *testing.T) {
	t.Setenv("S3_BUCKET", "")
	t.Setenv("S3_PRESERVE_LOCAL_URLS", "true")
	dir := filepath.Join(t.TempDir(), "uploads")
	t.Setenv("LOCAL_UPLOAD_DIR", dir)
	_, h := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{})
	if _, err := os.Stat(dir); h.Storage != nil || !os.IsNotExist(err) {
		t.Fatal("S3 migration enabled without a bucket must disable storage and leave local uploads unwritable by the server")
	}
}

// Use a disposable, browser-reachable S3 endpoint, a private bucket and a
// synthetic video fixture. The normal test suite does not need an S3 service.
func TestS3AttachmentMigration(t *testing.T) {
	endpoint := os.Getenv("TEST_ATTACHMENT_S3_ENDPOINT")
	videoPath := os.Getenv("TEST_ATTACHMENT_VIDEO")
	if endpoint == "" || videoPath == "" {
		t.Skip("requires a disposable S3 endpoint and a synthetic video")
	}
	t.Setenv("ATTACHMENT_DOWNLOAD_MODE", "auto")
	t.Setenv("CLOUDFRONT_DOMAIN", "")
	t.Setenv("LOCAL_UPLOAD_BASE_URL", "https://api.example.test")
	t.Setenv("LOCAL_UPLOAD_DIR", t.TempDir())
	t.Setenv("S3_BUCKET", "")
	t.Setenv("S3_PRESERVE_LOCAL_URLS", "false")
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jR90AAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	pdf := migrationPDF()
	issueID := testutil.New(testPool, testWorkspaceID, testUserID).Issue(t, "Storage migration fixture")

	newRouter := func() (http.Handler, storage.Storage) {
		router, h := NewRouterWithOptions(testPool, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil, RouterOptions{})
		return router, h.Storage
	}
	call := func(router http.Handler, method, path, contentType string, body io.Reader) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, body)
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("X-Workspace-ID", testWorkspaceID)
		req.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	upload := func(router http.Handler, filename string, src io.Reader, attachToIssue bool) handler.AttachmentResponse {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		if attachToIssue {
			if err := form.WriteField("issue_id", issueID); err != nil {
				t.Fatal(err)
			}
		}
		part, err := form.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(part, src); err != nil {
			t.Fatal(err)
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		w := call(router, "POST", "/api/upload-file", form.FormDataContentType(), &body)
		var att handler.AttachmentResponse
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &att) != nil || att.ID == "" {
			t.Fatalf("upload %s: HTTP %d: %s", filename, w.Code, w.Body.String())
		}
		if attachToIssue && (att.IssueID == nil || *att.IssueID != issueID) {
			t.Fatalf("%s was not attached to the issue", filename)
		}
		if attachToIssue && att.URL != att.MarkdownURL {
			t.Fatalf("%s did not expose a stable attachment URL", filename)
		}
		return att
	}
	checkRemote := func(router http.Handler, path, contentType string, payload []byte, videoSize int64) {
		t.Helper()
		w := call(router, "GET", path, "", nil)
		signed := w.Header().Get("Location")
		if w.Code != 302 || !strings.HasPrefix(signed, endpoint+"/") || w.Body.Len() > 2048 {
			t.Fatalf("backend %s: HTTP %d, response bytes %d, expected S3 redirect", path, w.Code, w.Body.Len())
		}
		req, err := http.NewRequestWithContext(t.Context(), "GET", signed, nil)
		if err != nil {
			t.Fatal("invalid presigned URL")
		}
		wantStatus := 200
		if videoSize > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", videoSize-4096))
			wantStatus = 206
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("S3 download failed: %T", err)
		}
		defer res.Body.Close()
		got, err := io.ReadAll(io.LimitReader(res.Body, 8192))
		if err != nil || res.StatusCode != wantStatus || !strings.HasPrefix(res.Header.Get("Content-Type"), contentType) || !bytes.Equal(got, payload) {
			t.Fatalf("object read %s: HTTP %d, type %s, bytes %d", path, res.StatusCode, res.Header.Get("Content-Type"), len(got))
		}
		if videoSize > 0 && res.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", videoSize-4096, videoSize-1, videoSize) {
			t.Fatalf("range mismatch: %s", res.Header.Get("Content-Range"))
		}
		t.Logf("API %s: 302 (%d redirect bytes); direct S3: %d %s (%d file bytes)", path, w.Body.Len(), res.StatusCode, contentType, len(got))
	}

	localRouter, local := newRouter()
	image := upload(localRouter, "old-inline.png", bytes.NewReader(png), false)
	report := upload(localRouter, "old-report.pdf", bytes.NewReader(pdf), true)
	profile := call(localRouter, "PATCH", "/api/me", "application/json", strings.NewReader(fmt.Sprintf(`{"avatar_url":%q}`, image.URL)))
	var user struct {
		AvatarURL string `json:"avatar_url"`
	}
	if profile.Code != 200 || json.Unmarshal(profile.Body.Bytes(), &user) != nil || !strings.Contains(user.AvatarURL, "/api/avatars/") {
		t.Fatalf("set local avatar: HTTP %d: %s", profile.Code, profile.Body.String())
	}

	t.Setenv("S3_BUCKET", "tevo-multica-files")
	t.Setenv("AWS_ENDPOINT_URL", endpoint)
	t.Setenv("S3_REGION", "auto")
	t.Setenv("S3_PRESERVE_LOCAL_URLS", "true")
	remoteRouter, remote := newRouter()
	if remote == nil {
		t.Fatal("S3 storage not configured")
	}
	for _, fixture := range []struct {
		att  handler.AttachmentResponse
		body []byte
	}{{image, png}, {report, pdf}} {
		raw := fixture.att.URL
		if fixture.att.IssueID != nil {
			if err := testPool.QueryRow(t.Context(), "SELECT url FROM attachment WHERE id = $1", fixture.att.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
		}
		key := local.KeyFromURL(raw)
		if _, err := remote.Upload(t.Context(), key, fixture.body, fixture.att.ContentType, fixture.att.Filename); err != nil {
			t.Fatalf("copy old file: %v", err)
		}
		checkRemote(remoteRouter, fixture.att.DownloadURL, fixture.att.ContentType, fixture.body, 0)
	}
	checkRemote(remoteRouter, user.AvatarURL, "image/png", png, 0)
	metadata := call(remoteRouter, "GET", strings.TrimSuffix(image.DownloadURL, "/download")+"/download-metadata", "", nil)
	var inline handler.AttachmentResponse
	if metadata.Code != 200 || json.Unmarshal(metadata.Body.Bytes(), &inline) != nil || !strings.HasPrefix(inline.DownloadURL, endpoint+"/") {
		t.Fatal("inline image metadata must return a current S3 URL")
	}

	video, err := os.Open(videoPath)
	if err != nil {
		t.Fatal(err)
	}
	defer video.Close()
	att := upload(remoteRouter, "new-video.mp4", video, true)
	var storedURL string
	if err := testPool.QueryRow(t.Context(), "SELECT url FROM attachment WHERE id = $1", att.ID).Scan(&storedURL); err != nil {
		t.Fatal(err)
	}
	key := remote.KeyFromURL(storedURL)
	if att.SizeBytes < 98<<20 || att.SizeBytes > 100<<20 || local.KeyFromURL(storedURL) != key {
		t.Fatalf("expected a near-limit video with a rollback-compatible key, got %d bytes", att.SizeBytes)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("LOCAL_UPLOAD_DIR"), filepath.FromSlash(key))); !os.IsNotExist(err) {
		t.Fatal("S3 upload persisted a local copy")
	}
	tail := make([]byte, 4096)
	if _, err := video.ReadAt(tail, att.SizeBytes-int64(len(tail))); err != nil {
		t.Fatal(err)
	}
	checkRemote(remoteRouter, att.DownloadURL, "video/mp4", tail, att.SizeBytes)

	object, err := remote.GetReader(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer object.Close()
	if _, err := local.(*storage.LocalStorage).UploadStream(t.Context(), key, object, att.SizeBytes, att.ContentType, att.Filename); err != nil {
		t.Fatal(err)
	}
	t.Setenv("S3_BUCKET", "")
	t.Setenv("S3_PRESERVE_LOCAL_URLS", "false")
	rolledBack, _ := newRouter()
	for _, path := range []string{image.DownloadURL, report.DownloadURL, user.AvatarURL} {
		if w := call(rolledBack, "GET", path, "", nil); w.Code != 200 {
			t.Fatalf("rollback %s: HTTP %d", path, w.Code)
		}
	}
	// Use a tail range so the recorder does not buffer another 100 MiB.
	req := httptest.NewRequest("GET", att.DownloadURL, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-", att.SizeBytes-int64(len(tail))))
	w := httptest.NewRecorder()
	rolledBack.ServeHTTP(w, req)
	if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), tail) {
		t.Fatalf("rollback video: HTTP %d, bytes %d", w.Code, w.Body.Len())
	}
	t.Log("rollback: old image, PDF, avatar and new video bytes readable through local storage")
}
