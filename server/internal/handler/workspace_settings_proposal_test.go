package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// knownSettings is the workspace settings every test starts from; its compact,
// key-sorted JSON is the canonical form before_hash covers.
const knownSettings = `{"pr_merge_status":"done","github_enabled":true,"internal_counter":1}`
const knownSettingsCanonical = `{"github_enabled":true,"internal_counter":1,"pr_merge_status":"done"}`

type settingsProposalFixture struct {
	proposalFixture
	userID string
}

func newSettingsProposalFixture(t *testing.T) settingsProposalFixture {
	t.Helper()
	f := settingsProposalFixture{proposalFixture: newProposalFixture(t), userID: testUserID}
	var original string
	dbfx.QueryRow(t, `SELECT settings::text FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&original)
	dbfx.Exec(t, `UPDATE workspace SET settings = $2::jsonb WHERE id = $1`, testWorkspaceID, knownSettings)
	dbfx.Cleanup(t, `UPDATE workspace SET settings = $2::jsonb WHERE id = $1`, testWorkspaceID, original)
	dbfx.Cleanup(t, `DELETE FROM agent_config_proposal WHERE workspace_id = $1 AND target_kind = 'workspace' AND requester_agent_id = $2`, testWorkspaceID, f.requesterID)
	return f
}

func (f settingsProposalFixture) request(body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/settings-proposals", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-ID", f.userID)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("X-Actor-Source", "task_token")
	req.Header.Set("X-Agent-ID", f.requesterID)
	req.Header.Set("X-Task-ID", f.taskID)
	return withURLParam(req, "id", testWorkspaceID)
}

func (f settingsProposalFixture) propose(t *testing.T, body string, want int) *testutil.Response {
	t.Helper()
	return testutil.Call(t, testHandler.CreateWorkspaceSettingsProposal, f.request(body)).Want(want)
}

// snapshot is everything a proposal must leave untouched: the workspace
// settings and update stamp, the requester's runs and native questions.
func (f settingsProposalFixture) snapshot(t *testing.T) string {
	t.Helper()
	var s string
	dbfx.QueryRow(t, `SELECT concat_ws('|', settings::text, updated_at,
		(SELECT count(*) FROM agent_task_queue WHERE agent_id = $2),
		(SELECT count(*) FROM comment WHERE workspace_id = $1 AND question IS NOT NULL))
		FROM workspace WHERE id = $1`, testWorkspaceID, f.requesterID).Scan(&s)
	return s
}

func (f settingsProposalFixture) stored(t *testing.T) int {
	t.Helper()
	return dbfx.Count(t, `SELECT count(*) FROM agent_config_proposal WHERE workspace_id = $1 AND target_kind = 'workspace' AND requester_agent_id = $2`,
		testWorkspaceID, f.requesterID)
}

type settingsProposal struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	TargetKind string `json:"target_kind"`
	TaskID     string `json:"task_id"`
	SourceKind string `json:"source_kind"`
	SourceID   string `json:"source_id"`
	Changes    struct {
		Patch map[string]any   `json:"patch"`
		Diff  []map[string]any `json:"diff"`
	} `json:"changes"`
}

func decodeSettingsProposal(t *testing.T, res *testutil.Response) settingsProposal {
	t.Helper()
	var p settingsProposal
	if err := json.Unmarshal(res.Body.Bytes(), &p); err != nil {
		t.Fatalf("response %s: %v", res.Text(), err)
	}
	return p
}

// captureLogs routes the default logger into a buffer for the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestWorkspaceSettingsProposal_OnlyAnActiveRunOfAMemberProposes(t *testing.T) {
	f := newSettingsProposalFixture(t)
	body := `{"patch":{"github_enabled":false},"reason":"turn GitHub off"}`
	finished := f
	finished.taskID = f.task(t, "completed")
	// A guest's run cannot read or propose workspace configuration.
	suffix := uuid.NewString()[:8]
	guest := f
	guest.userID = dbfx.User(t, "settings-guest-"+suffix, "settings-guest-"+suffix+"@multica.ai")
	dbfx.Member(t, testWorkspaceID, guest.userID, "guest")
	guest.taskID = f.task(t, "running", testutil.Cols{"originator_user_id": guest.userID})
	before := f.snapshot(t)

	member := f.request(body)
	member.Header.Del("X-Actor-Source")
	testutil.Call(t, testHandler.CreateWorkspaceSettingsProposal, member).Want(http.StatusForbidden)

	finished.propose(t, body, http.StatusForbidden)

	otherAgent := f.request(body)
	otherAgent.Header.Set("X-Agent-ID", f.targetID)
	testutil.Call(t, testHandler.CreateWorkspaceSettingsProposal, otherAgent).Want(http.StatusForbidden)

	guest.propose(t, body, http.StatusForbidden)

	if n := f.stored(t); n != 0 {
		t.Fatalf("denied requests stored %d proposals", n)
	}
	if after := f.snapshot(t); after != before {
		t.Fatalf("denied requests changed state:\nbefore %s\nafter  %s", before, after)
	}
}

func TestWorkspaceSettingsProposal_RejectsUnknownAndSecretInput(t *testing.T) {
	f := newSettingsProposalFixture(t)
	logs := captureLogs(t)
	before := f.snapshot(t)
	const secret = "ghp_" + "Zx9Yw8Vu7Ts6Rq5Po4Nm3Lk2Ji1Hg0Fe"
	for name, tc := range map[string]struct{ body, want string }{
		"unknown key":      {`{"patch":{"theme":"dark"},"reason":"r"}`, "unknown settings key"},
		"secret key":       {`{"patch":{"github_token":"` + secret + `"},"reason":"r"}`, "credentials"},
		"secret-ish key":   {`{"patch":{"webhook_secret":"` + secret + `"},"reason":"r"}`, "credentials"},
		"auth key":         {`{"patch":{"github_auth":"x"},"reason":"r"}`, "credentials"},
		"secret value":     {`{"patch":{"pr_merge_status":"` + secret + `"},"reason":"r"}`, "credentials"},
		"platform token":   {`{"patch":{"pr_merge_status":"mat_` + secret + `"},"reason":"r"}`, "credentials"},
		"secret in reason": {`{"patch":{"github_enabled":false},"reason":"use ` + secret + `"}`, "credentials"},
		"wrong type":       {`{"patch":{"github_enabled":"no"},"reason":"r"}`, "github_enabled"},
		"bad enum":         {`{"patch":{"agent_git_identity_mode":"robot"},"reason":"r"}`, "agent_git_identity_mode"},
		"duplicate key":    {`{"patch":{"github_enabled":false,"github_enabled":true},"reason":"r"}`, "duplicate"},
		"empty patch":      {`{"patch":{},"reason":"r"}`, "patch"},
		"no change":        {`{"patch":{"github_enabled":true},"reason":"r"}`, "changes nothing"},
		"no reason":        {`{"patch":{"github_enabled":false}}`, "reason"},
		"unknown field":    {`{"patch":{"github_enabled":false},"reason":"r","apply":true}`, "invalid request body"},
		"two objects":      {`{"patch":{"github_enabled":false},"reason":"r"}{}`, "exactly one"},
	} {
		t.Run(name, func(t *testing.T) {
			res := f.propose(t, tc.body, http.StatusBadRequest)
			if !strings.Contains(res.Text(), tc.want) {
				t.Fatalf("error %s, want it to mention %q", res.Text(), tc.want)
			}
			if strings.Contains(res.Text(), secret) {
				t.Fatalf("response echoes the secret: %s", res.Text())
			}
		})
	}
	if strings.Contains(logs.String(), secret) {
		t.Fatalf("logs hold the secret: %s", logs.String())
	}
	if n := f.stored(t); n != 0 {
		t.Fatalf("rejected requests stored %d proposals", n)
	}
	if after := f.snapshot(t); after != before {
		t.Fatalf("rejected requests changed state:\nbefore %s\nafter  %s", before, after)
	}
}

func TestWorkspaceSettingsProposal_StoresExactDiffWithoutApplying(t *testing.T) {
	f := newSettingsProposalFixture(t)
	before := f.snapshot(t)
	res := f.propose(t, `{"patch":{"pr_merge_status":null,"github_enabled":false,"agent_git_identity_mode":"bot"},"reason":"bot identity, no auto status"}`, http.StatusCreated)
	got := decodeSettingsProposal(t, res)
	if got.Status != "pending" || got.TargetKind != "workspace" || got.TaskID != f.taskID || got.SourceKind != "comment" || got.SourceID != f.commentID {
		t.Fatalf("proposal binding = %+v", got)
	}
	wantDiff := []map[string]any{
		{"key": "agent_git_identity_mode", "before": nil, "after": "bot"},
		{"key": "github_enabled", "before": true, "after": false},
		{"key": "pr_merge_status", "before": "done", "after": nil},
	}
	if !reflect.DeepEqual(got.Changes.Diff, wantDiff) {
		t.Fatalf("diff = %v, want %v", got.Changes.Diff, wantDiff)
	}
	wantPatch := map[string]any{"pr_merge_status": nil, "github_enabled": false, "agent_git_identity_mode": "bot"}
	if !reflect.DeepEqual(got.Changes.Patch, wantPatch) {
		t.Fatalf("patch = %v, want %v", got.Changes.Patch, wantPatch)
	}
	if strings.Contains(res.Text(), "internal_counter") || strings.Contains(res.Text(), "before_hash") {
		t.Fatalf("response echoes unpatched settings or the server hash: %s", res.Text())
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM agent_config_proposal WHERE id = $1 AND target_kind = 'workspace'
		AND target_agent_id IS NULL AND before_hash = $2`, got.ID, sha256Hex(knownSettingsCanonical)); n != 1 {
		t.Fatalf("stored proposal with the canonical settings hash = %d, want 1", n)
	}
	if after := f.snapshot(t); after != before {
		t.Fatalf("proposal changed state:\nbefore %s\nafter  %s", before, after)
	}
}

func TestWorkspaceSettingsProposal_DeduplicatesByRequestKey(t *testing.T) {
	f := newSettingsProposalFixture(t)
	before := f.snapshot(t)
	body := `{"patch":{"github_enabled":false},"reason":"off","request_key":"s1"}`
	first := decodeSettingsProposal(t, f.propose(t, body, http.StatusCreated))
	second := decodeSettingsProposal(t, f.propose(t, body, http.StatusOK))
	if first.ID != second.ID {
		t.Fatalf("retry created %s and %s", first.ID, second.ID)
	}
	f.propose(t, `{"patch":{"github_enabled":false},"reason":"another reason","request_key":"s1"}`, http.StatusConflict)

	auto := `{"patch":{"co_authored_by_enabled":false},"reason":"no trailer"}`
	a1 := decodeSettingsProposal(t, f.propose(t, auto, http.StatusCreated))
	a2 := decodeSettingsProposal(t, f.propose(t, auto, http.StatusOK))
	if a1.ID != a2.ID || a1.ID == first.ID {
		t.Fatalf("identical input without a key must return one proposal: %s %s", a1.ID, a2.ID)
	}
	// A retry returns the saved proposal and its diff even after settings moved.
	if after := f.snapshot(t); after != before {
		t.Fatalf("proposals changed state:\nbefore %s\nafter  %s", before, after)
	}
	dbfx.Exec(t, `UPDATE workspace SET settings = '{"github_enabled":false}'::jsonb WHERE id = $1`, testWorkspaceID)
	retried := decodeSettingsProposal(t, f.propose(t, body, http.StatusOK))
	if retried.ID != first.ID || !reflect.DeepEqual(retried.Changes.Diff, first.Changes.Diff) {
		t.Fatalf("retry after a settings change = %+v, want %+v", retried, first)
	}
	if n := f.stored(t); n != 2 {
		t.Fatalf("stored proposals = %d, want 2", n)
	}
}

// The built `multica workspace propose-settings`, run as an agent run with its
// task token, reaches the handler through the real auth and membership
// middleware; the run's identity comes from the token, never the client.
func TestWorkspaceSettingsProposal_CLIThroughTaskToken(t *testing.T) {
	f := newSettingsProposalFixture(t)
	bin := buildProposalCLI(t)
	token, err := auth.GenerateAgentTaskToken()
	if err != nil {
		t.Fatal(err)
	}
	dbfx.Insert(t, "task_token", testutil.Cols{"token_hash": auth.HashToken(token), "task_id": f.taskID, "agent_id": f.requesterID,
		"workspace_id": testWorkspaceID, "user_id": testUserID, "expires_at": testutil.Raw(`now() + interval '1 hour'`)})
	dbfx.Cleanup(t, `DELETE FROM task_token WHERE task_id = $1`, f.taskID)
	router := chi.NewRouter()
	router.With(middleware.Auth(testHandler.Queries, nil, nil), middleware.RequireWorkspaceMemberFromURL(testHandler.Queries, "id")).
		Post("/api/workspaces/{id}/settings-proposals", testHandler.CreateWorkspaceSettingsProposal)
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	run := func(flags ...string) (string, string) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		home := t.TempDir()
		cmd := exec.CommandContext(ctx, bin, append([]string{"workspace", "propose-settings"}, flags...)...)
		cmd.Dir = t.TempDir()
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "MULTICA_SERVER_URL=" + srv.URL, "MULTICA_TOKEN=" + token,
			"MULTICA_WORKSPACE_ID=" + testWorkspaceID, "MULTICA_AGENT_ID=" + f.requesterID, "MULTICA_TASK_ID=" + f.taskID}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		_ = cmd.Run()
		return stdout.String(), stderr.String()
	}
	before := f.snapshot(t)
	patch := `{"github_enabled":false,"pr_merge_status":null}`
	out, errOut := run("--patch", patch, "--reason", "pause GitHub", "--request-key", "cli-1")
	var first settingsProposal
	if err := json.Unmarshal([]byte(out), &first); err != nil || first.Status != "pending" || first.SourceID != f.commentID {
		t.Fatalf("propose-settings = %q %q", out, errOut)
	}
	wantDiff := []map[string]any{{"key": "github_enabled", "before": true, "after": false}, {"key": "pr_merge_status", "before": "done", "after": nil}}
	if !reflect.DeepEqual(first.Changes.Diff, wantDiff) {
		t.Fatalf("diff = %v, want %v", first.Changes.Diff, wantDiff)
	}
	out, _ = run("--patch", patch, "--reason", "pause GitHub", "--request-key", "cli-1")
	var retry settingsProposal
	if json.Unmarshal([]byte(out), &retry) != nil || retry.ID != first.ID {
		t.Fatalf("retry = %q, want proposal %s", out, first.ID)
	}
	const secret = "ghp_" + "Zx9Yw8Vu7Ts6Rq5Po4Nm3Lk2Ji1Hg0Fe"
	out, errOut = run("--patch", `{"github_token":"`+secret+`"}`, "--reason", "r")
	if out != "" || !strings.Contains(errOut, "must not contain credentials") || strings.Contains(errOut, secret) {
		t.Fatalf("secret patch: stdout %q stderr %q", out, errOut)
	}
	if after := f.snapshot(t); after != before {
		t.Fatalf("CLI proposals changed state:\nbefore %s\nafter  %s", before, after)
	}
	t.Logf("CLI: proposal %s pending on comment %s, retry same id, secret patch 400 without echo, settings unchanged", first.ID, first.SourceID)
}
