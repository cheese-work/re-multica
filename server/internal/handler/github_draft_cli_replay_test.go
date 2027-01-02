package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestManagedDraftCLIConcurrency(t *testing.T) {
	cli := os.Getenv("MULTICA_TEST_DRAFT_CLI")
	if cli == "" {
		t.Skip("set MULTICA_TEST_DRAFT_CLI to a locally built Multica CLI")
	}

	const repo = "https://github.com/example/allowed"
	setHandlerTestWorkspaceRepos(t, []map[string]string{{"url": repo}})
	dbfx.Exec(t, `UPDATE workspace SET settings = settings || '{"agent_git_identity_mode":"bot"}'::jsonb WHERE id=$1`, testWorkspaceID)
	linkGitHubInstallation(t, testWorkspaceID, "example")
	project := dbfx.Project(t, "Draft CLI capacity replay")
	issue := dbfx.Issue(t, "Draft CLI fixture", testutil.Cols{"project_id": project})
	runtimeID := dbfx.Runtime(t, "Draft CLI runtime", testutil.Cols{"owner_id": testUserID})
	agentID := dbfx.Agent(t, "Draft CLI agent", runtimeID, testutil.Cols{"owner_id": testUserID})
	taskID := dbfx.Task(t, agentID, testutil.Cols{
		"issue_id": issue, "runtime_id": runtimeID, "originator_user_id": testUserID, "accountable_user_id": testUserID,
	})
	claimAndStartManagedRepoTestTask(t, agentID, runtimeID, taskID)
	dbfx.Cleanup(t, "DELETE FROM draft_pr_reservation WHERE workspace_id = $1 AND project_id = $2", testWorkspaceID, project)

	for n := 1; n <= 9; n++ {
		var id string
		dbfx.QueryRow(t, `INSERT INTO github_pull_request
			(workspace_id, installation_id, repo_owner, repo_name, pr_number, title, state, html_url, pr_created_at, pr_updated_at)
			VALUES ($1, 0, 'example', 'allowed', $2::int, 'Existing draft', 'open', 'https://example.test/pull/' || ($2::int)::text, now(), now()) RETURNING id`, testWorkspaceID, n).Scan(&id)
		dbfx.Cleanup(t, "DELETE FROM github_pull_request WHERE id = $1", id)
		dbfx.InsertNoID(t, "issue_pull_request", testutil.Cols{"issue_id": issue, "pull_request_id": id},
			"issue_id = $1 AND pull_request_id = $2", issue, id)
	}

	var ready atomic.Int32
	_, key := generateTestRSAKeyPEM(t)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"synthetic","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case r.URL.Path == "/repos/example/allowed":
			fmt.Fprint(w, `{"full_name":"example/allowed","archived":false}`)
		case r.URL.Path == "/repos/example/allowed/pulls":
			if r.URL.Query().Get("state") == "all" {
				fmt.Fprint(w, "[]")
				return
			}
			rows := make([]json.RawMessage, 0, 9)
			for n := 1; n <= 9; n++ {
				rows = append(rows, json.RawMessage(fmt.Sprintf(
					`{"number":%d,"state":"open","draft":%t,"head":{"label":"example:draft-%d"},"base":{"ref":"main","repo":{"full_name":"example/allowed"}}}`,
					n, int32(n) <= 9-ready.Load(), n)))
			}
			_ = json.NewEncoder(w).Encode(rows)
		default:
			http.NotFound(w, r)
		}
	}))
	defer github.Close()
	old := testHandler.PRRefresh
	testHandler.PRRefresh = ghsnapshot.NewManager(ghsnapshot.NewClient("424242", key, github.URL, github.Client()), testHandler.Queries, testPool, nil)
	defer func() { testHandler.PRRefresh = old }()

	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body daemonGitHubRepoTokenRequest
		if r.URL.Path != "/repo/gh-auth" || r.Header.Get("Authorization") != "Bearer synthetic-task" ||
			json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "unexpected daemon request", http.StatusBadRequest)
			return
		}
		if body.Draft == nil {
			fmt.Fprint(w, `{"mode":"bot","token":"synthetic-gh"}`)
			return
		}
		body.TaskID = taskID
		req := newRequest(http.MethodPost, "/github/repo-token", body)
		req.Header.Set("X-User-ID", testUserID)
		result := httptest.NewRecorder()
		testHandler.IssueDaemonGitHubRepoToken(result, withURLParam(req, "workspaceId", testWorkspaceID))
		if result.Code != http.StatusOK {
			http.Error(w, result.Body.String(), result.Code)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"mode": "draft", "draft": json.RawMessage(result.Body.Bytes())})
	}))
	defer daemon.Close()
	dir := t.TempDir()
	gh := filepath.Join(dir, "gh-fixture")
	if err := os.WriteFile(gh, []byte(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "new-13" ]; then
    printf 'connection lost after submission\n' >&2
    exit 1
  fi
done
printf 'created\n'
`), 0700); err != nil {
		t.Fatal(err)
	}

	run := func(n int, flags ...string) string {
		args := []string{"repo", "gh-proxy", "--", "pr", "create", "--draft",
			"-R", "example/allowed", "--head", "new-" + strconv.Itoa(n), "--base", "main"}
		cmd := exec.CommandContext(t.Context(), cli, append(args, flags...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "MULTICA_DAEMON_PORT="+strings.TrimPrefix(daemon.URL, "http://127.0.0.1:"),
			"MULTICA_TOKEN=synthetic-task", "MULTICA_REAL_GH_PATH="+gh, "MULTICA_TASK_ENV_FILE=",
			"MULTICA_GH_GUARD_DIR=", "MULTICA_ISSUE_IDENTIFIER=")
		out, err := cmd.CombinedOutput()
		return fmt.Sprintf("%s (%v)", strings.TrimSpace(string(out)), err)
	}
	results := make(chan string, 2)
	go func() { results <- run(10, "--body", "CLI fixture") }()
	go func() { results <- run(11, "--body", "CLI fixture") }()
	a, b := <-results, <-results
	if a != "created (<nil>)" {
		a, b = b, a
	}
	if a != "created (<nil>)" || !strings.Contains(b, "ten open or reserved drafts") {
		t.Fatalf("concurrent create outcomes: %q, %q", a, b)
	}
	ready.Store(1)
	if got := run(12, "--body", "CLI fixture"); got != "created (<nil>)" {
		t.Fatalf("after a draft becomes ready: %s", got)
	}
	ready.Store(2)
	if got := run(13, "--body", "uncertain"); !strings.Contains(got, "connection lost after submission") {
		t.Fatalf("uncertain gh exit: %s", got)
	}
	if got := run(14, "--body", "CLI fixture"); !strings.Contains(got, "ten open or reserved drafts") {
		t.Fatalf("an uncertain create should retain its slot: %s", got)
	}
	ready.Store(3)
	if got := run(15); !strings.Contains(got, "requires --body") {
		t.Fatalf("before gh receives a rejected create: %s", got)
	}
	file := filepath.Join(dir, "body")
	if err := os.WriteFile(file, []byte("Alternate body fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := run(16, "--body-file", file); got != "created (<nil>)" {
		t.Fatalf("after releasing a rejected create: %s", got)
	}

}
