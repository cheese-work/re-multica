//go:build agentintegration

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

const (
	claudeConnectionTestModel         = "claude-haiku-4-5-20251001"
	claudeConnectionTestToken         = "multica-fixture-token"
	claudeConnectionTestAuthorization = "Bearer " + claudeConnectionTestToken
)

// This probe checks the Claude CLI's file and request contract against loopback
// endpoints with a dummy token. It does not require a logged-in CLI or a daemon.
//
// Run from server with MULTICA_RUN_REAL_AGENT_SMOKE=1, an absolute
// MULTICA_CLAUDE_FIXTURE_BIN and its exact MULTICA_CLAUDE_FIXTURE_VERSION:
//
//	go test -tags agentintegration ./pkg/agent -run '^TestClaudeModelConnectionCLIContract$' -count=1
func TestClaudeModelConnectionCLIContract(t *testing.T) {
	binary := os.Getenv("MULTICA_CLAUDE_FIXTURE_BIN")
	version := os.Getenv("MULTICA_CLAUDE_FIXTURE_VERSION")
	if binary == "" || version == "" || os.Getenv("MULTICA_RUN_REAL_AGENT_SMOKE") != "1" {
		t.Skip("opt in with MULTICA_RUN_REAL_AGENT_SMOKE=1 and supply MULTICA_CLAUDE_FIXTURE_BIN and MULTICA_CLAUDE_FIXTURE_VERSION")
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("MULTICA_CLAUDE_FIXTURE_BIN must be an absolute path")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	versionCommand := exec.CommandContext(ctx, binary, "--version")
	versionCommand.Env = []string{"PATH=" + os.Getenv("PATH")}
	output, err := versionCommand.CombinedOutput()
	if versionOutput := strings.TrimSpace(string(output)); err != nil || versionOutput != version+" (Claude Code)" {
		t.Fatalf("Claude version = %q, error = %v, want %q", versionOutput, err, version)
	}

	proxy := newClaudeConnectionFixture(t)
	repoEndpoint := newClaudeConnectionFixture(t)
	root := t.TempDir()
	repo := filepath.Join(root, "project")
	projects := filepath.Join(root, "conversation", "projects")
	writeClaudeConnectionFixture(t, filepath.Join(repo, "CLAUDE.md"), "RC422_REPO_BRIEF\n")
	writeClaudeConnectionFixture(t, filepath.Join(repo, ".claude", "skills", "repo-skill", "SKILL.md"),
		"---\nname: repo-skill\ndescription: RC422_REPO_SKILL\n---\nRepo fixture.\n")
	settings, err := json.Marshal(map[string]map[string]string{"env": {
		"ANTHROPIC_BASE_URL":       repoEndpoint.URL,
		"ANTHROPIC_CUSTOM_HEADERS": "x-fixture-repo: applied",
	}})
	if err != nil {
		t.Fatal(err)
	}
	writeClaudeConnectionFixture(t, filepath.Join(repo, ".claude", "settings.json"), string(settings))
	if err := os.MkdirAll(projects, 0o700); err != nil {
		t.Fatal(err)
	}

	run := func(config string, args ...string) ([]byte, error) {
		t.Helper()
		cmd := exec.CommandContext(ctx, binary, append([]string{
			"-p", "--model", claudeConnectionTestModel, "--max-turns", "1",
		}, args...)...)
		cmd.Dir = repo
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"CLAUDE_CONFIG_DIR=" + config,
			"ANTHROPIC_BASE_URL=" + proxy.URL,
			"ANTHROPIC_AUTH_TOKEN=" + claudeConnectionTestToken,
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
			"DISABLE_AUTOUPDATER=1",
			"HTTPS_PROXY=" + proxy.URL,
			"HTTP_PROXY=" + proxy.URL,
			"ALL_PROXY=" + proxy.URL,
			"NO_PROXY=127.0.0.1,localhost",
		}
		return cmd.CombinedOutput()
	}

	t.Run("proxy refuses missing or incorrect credentials", func(t *testing.T) {
		cases := []struct {
			name   string
			bearer string
			apiKey bool
		}{
			{name: "missing bearer"},
			{name: "wrong bearer", bearer: "Bearer wrong-fixture-token"},
			{name: "bearer and API key", bearer: claudeConnectionTestAuthorization, apiKey: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				endpoint := newClaudeConnectionFixture(t)
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.URL+"/v1/messages", strings.NewReader("{}"))
				if err != nil {
					t.Fatal(err)
				}
				if tc.bearer != "" {
					req.Header.Set("Authorization", tc.bearer)
				}
				if tc.apiKey {
					req.Header.Set("x-api-key", "unused-fixture-key")
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusUnauthorized {
					t.Errorf("credential check returned %d, want %d", resp.StatusCode, http.StatusUnauthorized)
				}
				endpoint.assertNoRequest(t)
			})
		}
	})

	t.Run("default sources load repo settings", func(t *testing.T) {
		if output, err := run(t.TempDir(), "RC422_CONTROL"); err != nil {
			t.Fatalf("Claude control: %v: %s", err, output)
		}
		repoEndpoint.assertRequest(t, "applied", "RC422_REPO_BRIEF", "RC422_REPO_SKILL")
		proxy.assertNoRequest(t)
	})

	session := uuid.NewString()
	if !t.Run("managed launch persists its transcript outside the attempt", func(t *testing.T) {
		config := t.TempDir() // Removed before the later subtests resume the session.
		writeClaudeConnectionFixture(t, filepath.Join(config, "CLAUDE.md"), "RC422_MULTICA_BRIEF\n")
		writeClaudeConnectionFixture(t, filepath.Join(config, "skills", "managed-skill", "SKILL.md"),
			"---\nname: managed-skill\ndescription: RC422_MULTICA_SKILL\n---\nMultica fixture.\n")
		linkClaudeConnectionFixture(t, config, projects)
		if output, err := run(config, "--setting-sources", "user", "--session-id", session, "RC422_FIRST_PROMPT"); err != nil {
			t.Fatalf("Claude managed launch: %v: %s", err, output)
		}
		proxy.assertRequest(t, "", "RC422_MULTICA_BRIEF", "RC422_MULTICA_SKILL", "RC422_FIRST_PROMPT")
		repoEndpoint.assertNoRequest(t)
	}) {
		return
	}

	t.Run("fresh attempt without its transcript rejects resume", func(t *testing.T) {
		output, err := run(t.TempDir(), "--setting-sources", "user", "--resume", session, "RC422_MISSING_STORE")
		if err == nil || !strings.Contains(strings.ToLower(string(output)), "no conversation found") {
			t.Fatalf("Claude resume without store = %v: %s", err, output)
		}
		proxy.assertNoRequest(t)
		repoEndpoint.assertNoRequest(t)
	})

	t.Run("fresh attempt with its transcript resumes", func(t *testing.T) {
		config := t.TempDir()
		linkClaudeConnectionFixture(t, config, projects)
		if output, err := run(config, "--setting-sources", "user", "--resume", session, "RC422_NEXT_PROMPT"); err != nil {
			t.Fatalf("Claude resume with store: %v: %s", err, output)
		}
		proxy.assertRequest(t, "", "RC422_FIRST_PROMPT", "RC422_NEXT_PROMPT")
		repoEndpoint.assertNoRequest(t)
	})
}

func writeClaudeConnectionFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func linkClaudeConnectionFixture(t *testing.T, config, projects string) {
	t.Helper()
	if err := os.Symlink(projects, filepath.Join(config, "projects")); err != nil {
		t.Fatal(err)
	}
}

type claudeConnectionRequest struct {
	body       []byte
	repoHeader string
}

type claudeConnectionFixture struct {
	URL      string
	requests chan claudeConnectionRequest
}

func newClaudeConnectionFixture(t *testing.T) claudeConnectionFixture {
	t.Helper()
	requests := make(chan claudeConnectionRequest, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		authorization := r.Header.Values("Authorization")
		if len(authorization) != 1 || authorization[0] != claudeConnectionTestAuthorization ||
			len(r.Header.Values("x-api-key")) != 0 {
			http.Error(w, "fixture requires its bearer token and no x-api-key", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
		if err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		select {
		case requests <- claudeConnectionRequest{body: body, repoHeader: r.Header.Get("x-fixture-repo")}:
		default:
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []struct{ name, payload string }{
			{"message_start", `{"type":"message_start","message":{"id":"msg_fixture","type":"message","role":"assistant","content":[],"model":"claude-haiku-4-5-20251001","stop_reason":null,"usage":{"input_tokens":1,"output_tokens":0}}}`},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.name, event.payload)
		}
	}))
	t.Cleanup(server.Close)
	return claudeConnectionFixture{URL: server.URL, requests: requests}
}

func (f claudeConnectionFixture) assertRequest(t *testing.T, header string, markers ...string) {
	t.Helper()
	select {
	case r := <-f.requests:
		if r.repoHeader != header {
			t.Errorf("repo settings marker header = %q, want %q", r.repoHeader, header)
		}
		if header == "" && bytes.Contains(r.body, []byte("RC422_REPO_")) {
			t.Error("managed request contains a repo instruction or skill marker")
		}
		for _, marker := range markers {
			if !bytes.Contains(r.body, []byte(marker)) {
				t.Errorf("request did not include %q", marker)
			}
		}
	default:
		t.Fatal("expected one request to fixture endpoint")
	}
	f.assertNoRequest(t)
}

func (f claudeConnectionFixture) assertNoRequest(t *testing.T) {
	t.Helper()
	select {
	case <-f.requests:
		t.Error("unexpected request to fixture endpoint")
	default:
	}
}
