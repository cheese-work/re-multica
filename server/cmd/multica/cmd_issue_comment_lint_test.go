package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/multica-ai/multica/server/internal/tooloutput"
	"github.com/multica-ai/multica/server/pkg/agent"
)

func TestCommentAddReadabilityAndCoverage(t *testing.T) {
	_, pythonErr := exec.LookPath("python3")
	const issueID = "11111111-1111-4111-8111-111111111111"
	const content = "Bình luận này ghi lại kết quả thử nghiệm cho một câu dài hơn giới hạn để xác nhận lệnh vẫn đăng bài và giữ đầu ra JSON hợp lệ."
	t.Chdir(t.TempDir())
	if err := os.WriteFile("draft.md", []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	var replays atomic.Bool
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/issues/"+issueID:
			_ = json.NewEncoder(w).Encode(map[string]string{"id": issueID})
		case r.Method == http.MethodPost && r.URL.Path == "/api/issues/"+issueID+"/comments":
			posts.Add(1)
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["content"] != content {
				t.Errorf("post did not preserve the draft: %v", err)
			}
			if replays.Load() {
				w.Header().Set("Idempotent-Replayed", "true")
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "comment-1"})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	setCLITestServerEnv(t, server.URL)

	for _, tc := range []struct {
		name, script                 string
		human, replay, missingPython bool
		wantPosts, checked, warns    int
	}{
		{name: "warning and new post", script: "def check(text):\n    assert 'Bình luận' in text\n    print('Split the sentence after at most 25 words')\n    return True", wantPosts: 1, checked: 1, warns: 1},
		{name: "advice and successful check", script: "def check(text):\n    print('Use a plain word')\n    return False", wantPosts: 1, checked: 1, warns: 1},
		{name: "clean", script: "def check(text): return False", wantPosts: 1, checked: 1},
		{name: "missing script", wantPosts: 1},
		{name: "missing Python", missingPython: true, script: "def check(text): print('should not run')", wantPosts: 1},
		{name: "script error", script: "def check(text): raise RuntimeError('broken')", wantPosts: 1},
		{name: "timeout", script: "import time\ndef check(text): time.sleep(20)", wantPosts: 1},
		{name: "human", human: true, script: "def check(text): print('should not run')"},
		{name: "replay does not count another post", replay: true, script: "def check(text): return False"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.script != "" && !tc.missingPython && !tc.human && !tc.replay && pythonErr != nil {
				t.Skip("python3 unavailable")
			}
			if tc.missingPython {
				t.Setenv("PATH", t.TempDir())
			}
			t.Setenv("MULTICA_TOKEN", "mat_fixture")
			t.Setenv("MULTICA_TASK_ID", "task-fixture")
			t.Setenv("MULTICA_AGENT_ID", "agent-fixture")
			if tc.human {
				t.Setenv("MULTICA_TOKEN", "test-token")
				t.Setenv("MULTICA_TASK_ID", "")
				t.Setenv("MULTICA_AGENT_ID", "")
			}
			dir := t.TempDir()
			script := filepath.Join(dir, "ste_pipeline.py")
			if tc.script != "" {
				if err := os.WriteFile(script, []byte(tc.script), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv(agent.CommentLintScriptEnv, script)
			t.Setenv(tooloutput.DirEnv, dir)

			cmd := newIssueCommentAddTestCmd()
			cmd.SetContext(context.Background())
			_ = cmd.Flags().Set("content-file", "draft.md")
			posts.Store(0)
			replays.Store(tc.replay)
			stderr := captureStderr(t)
			defer stderr.restore()
			stdout, err := captureStdout(t, func() error { return runIssueCommentAdd(cmd, []string{issueID}) })
			if err != nil || posts.Load() != 1 {
				t.Fatalf("post = %d, %v", posts.Load(), err)
			}
			var result map[string]string
			if err := json.Unmarshal([]byte(stdout), &result); err != nil || len(result) != 1 || result["id"] != "comment-1" {
				t.Fatalf("JSON response changed: %q (%v)", stdout, err)
			}
			report := stderr.read()
			if strings.Count(report, "Writing warning:") != tc.warns || strings.Contains(report, "Traceback") {
				t.Fatalf("unexpected stderr: %q", report)
			}
			if tc.name == "warning and new post" && !strings.Contains(report, "at most 25 words") {
				t.Fatalf("missing sentence warning: %q", report)
			}
			want := tooloutput.Counts{CommentPosts: tc.wantPosts, CommentsChecked: tc.checked, CommentWarnings: tc.warns}
			if got := tooloutput.TakeCounts(dir); got != want {
				t.Fatalf("coverage = %+v, want %+v", got, want)
			}
		})
	}
}
