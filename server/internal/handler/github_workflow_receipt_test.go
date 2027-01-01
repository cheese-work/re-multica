package handler

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestGitHubWebhookWorkflowRunReceipt(t *testing.T) {
	const secret = "workflow-replay-secret"
	t.Setenv("GITHUB_WEBHOOK_SECRET", secret)
	handler := &Handler{}

	// Reconstructed from the run API and the documented workflow_run.completed
	// envelope. The installation ID is synthetic.
	for _, tc := range []struct {
		id         string
		conclusion string
	}{
		{"52882572260", "failure"},
		{"52989189401", "success"},
		{"52890861328", "success"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			body, err := os.ReadFile("testdata/main_ci/" + tc.id + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write(body)
			req := httptest.NewRequest(http.MethodPost, "/api/webhooks/github", bytes.NewReader(body))
			req.Header.Set("X-GitHub-Event", "workflow_run")
			req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
			res := httptest.NewRecorder()
			handler.HandleGitHubWebhook(res, req)
			if res.Code != http.StatusAccepted {
				t.Fatalf("HTTP status = %d, want 202", res.Code)
			}
			var receipt struct {
				RunID      json.Number `json:"run_id"`
				Attempt    int         `json:"attempt"`
				Conclusion string      `json:"conclusion"`
			}
			if err := json.Unmarshal(log.Bytes(), &receipt); err != nil {
				t.Fatalf("expected one JSON workflow_run receipt: %v", err)
			}
			if string(receipt.RunID) != tc.id || receipt.Attempt != 1 || receipt.Conclusion != tc.conclusion {
				t.Fatalf("unexpected receipt: %+v", receipt)
			}
			if bytes.Contains(log.Bytes(), []byte("head_sha")) || bytes.Contains(log.Bytes(), []byte("repository")) {
				t.Fatal("receipt includes payload fields beyond the run metadata")
			}
		})
	}
}
