package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/agentreview"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestRC1564NeutralTevoCommitLosesKnownAuthorLab(t *testing.T) {
	f := newAgentReviewFixtureForOwner(t, "codex", "tevo-studio")
	pr, err := testHandler.Queries.GetGitHubPullRequestByID(t.Context(), parseUUID(f.prID))
	if err != nil {
		t.Fatal(err)
	}
	source := agentReviewSource{
		files:       []string{"docs/guide.md"},
		authors:     []string{f.authorName + " (Multica)"},
		shas:        []string{reviewHeadH},
		authoredAt:  []pgtype.Timestamptz{{Time: reviewCommitTime, Valid: true}},
		committedAt: []pgtype.Timestamptz{{Time: reviewCommitTime, Valid: true}},
	}
	source.meta.Head.SHA = reviewHeadH
	source.meta.Base.SHA = reviewBaseB
	source.meta.Labels = []struct{ Name string }{}
	pass := &agentreview.Pass{HeadSHA: reviewHeadH, BaseSHA: reviewBaseB, Labels: []string{}, ReviewerLab: "openai"}
	check := func(pr db.GithubPullRequest, pass *agentreview.Pass, state, reason string) agentreview.PR {
		t.Helper()
		resolved, err := testHandler.resolveAgentReviewSource(t.Context(), pr, source)
		if err != nil {
			t.Fatal(err)
		}
		if got := agentreview.Decide(resolved, pass); string(got.State) != state || !strings.Contains(got.Description, reason) {
			t.Fatalf("author %q, labs %q, state %s: %s", resolved.AuthorNames, resolved.AuthorLabs, got.State, got.Description)
		}
		return resolved
	}
	check(pr, pass, string(agentreview.StateSuccess), "PASS")
	source.authors = []string{"Tevo Studio"}
	check(pr, pass, string(agentreview.StateFailure), "lab unknown")

	const daemonID = "tevo-receipt-daemon"
	repo := "https://github.com/tevo-studio/" + f.repo
	wrongRepo := repo + "-other"
	setHandlerTestWorkspaceRepos(t, []map[string]string{{"url": repo}, {"url": wrongRepo}})
	dbfx.Exec(t, `UPDATE workspace SET settings = settings || '{"agent_git_identity_mode":"bot"}'::jsonb WHERE id=$1`, testWorkspaceID)
	t.Cleanup(func() {
		dbfx.Exec(t, `UPDATE workspace SET settings = settings - 'agent_git_identity_mode' WHERE id=$1`, testWorkspaceID)
	})
	project := dbfx.Project(t, "Commit receipt scope")
	dbfx.Exec(t, `INSERT INTO project_resource (project_id,workspace_id,resource_type,resource_ref,position)
        VALUES ($1,$2,'github_repo',jsonb_build_object('url',$3::text),0)`, project, testWorkspaceID, repo)
	dbfx.Cleanup(t, `DELETE FROM project_resource WHERE project_id=$1`, project)
	dbfx.Exec(t, `UPDATE issue SET project_id=$2 WHERE id=$1`, f.issueID, project)
	runtime := dbfx.Runtime(t, "Receipt runtime", testutil.Cols{"provider": "claude", "daemon_id": daemonID})
	run := func(agent, runtime string) string {
		id := dbfx.Task(t, agent, testutil.Cols{"issue_id": f.issueID, "runtime_id": runtime})
		claimAndStartManagedRepoTestTask(t, agent, runtime, id)
		dbfx.Cleanup(t, `DELETE FROM agent_commit_receipt WHERE task_id=$1`, id)
		return id
	}
	author := dbfx.Agent(t, "Receipt author", runtime)
	authorRun := run(author, runtime)

	report := func(url, sha, task, daemon, workspace string, status int) {
		t.Helper()
		fields := map[string]string{"task_id": task, "repo_url": url, "sha": sha}
		r := newDaemonTokenRequest(http.MethodPost, "/github/commit-receipts", fields, workspace, daemon)
		r = r.WithContext(middleware.WithDaemonTokenOwnerID(r.Context(), testUserID))
		w := httptest.NewRecorder()
		testHandler.ReportAgentCommitReceipt(w, withURLParam(r, "workspaceId", workspace))
		if w.Code != status {
			t.Fatalf("receipt status = %d, want %d: %s", w.Code, status, w.Body)
		}
	}
	report(repo, reviewHeadH, authorRun, "different-daemon", testWorkspaceID, http.StatusForbidden)
	report(repo, reviewHeadH, authorRun, daemonID, "f6dd6891-f32e-4257-a881-7825ec5a30f1", http.StatusForbidden)
	report(wrongRepo, reviewHeadH, authorRun, daemonID, testWorkspaceID, http.StatusForbidden)
	report(repo, "invalid-sha", authorRun, daemonID, testWorkspaceID, http.StatusBadRequest)
	report(repo, reviewHeadH, authorRun, daemonID, testWorkspaceID, http.StatusNoContent)
	report(repo, reviewHeadH, authorRun, daemonID, testWorkspaceID, http.StatusNoContent)
	t.Run("daemon PAT through middleware", func(t *testing.T) {
		pat, _ := insertTestPAT(t, time.Now().Add(time.Hour))
		req := newRequest(http.MethodPost, "/github/commit-receipts", map[string]string{"task_id": authorRun, "repo_url": repo, "sha": reviewHeadH})
		req.Header.Set("Authorization", "Bearer "+pat)
		w := httptest.NewRecorder()
		middleware.DaemonAuth(testHandler.Queries, nil, nil)(http.HandlerFunc(testHandler.ReportAgentCommitReceipt)).
			ServeHTTP(w, withURLParam(req, "workspaceId", testWorkspaceID))
		if w.Code != http.StatusNoContent {
			t.Fatalf("PAT receipt = %d: %s", w.Code, w.Body)
		}
	})
	t.Run("agent task bearer cannot report a receipt", func(t *testing.T) {
		req := newRequest(http.MethodPost, "/github/commit-receipts", map[string]string{"task_id": authorRun, "repo_url": repo, "sha": reviewHeadH})
		req.Header.Set("Authorization", "Bearer task-fixture")
		req.Header.Set("X-Actor-Source", "daemon_token")
		w := httptest.NewRecorder()
		middleware.DaemonAuth(testHandler.Queries, nil, nil)(http.HandlerFunc(testHandler.ReportAgentCommitReceipt)).
			ServeHTTP(w, withURLParam(req, "workspaceId", testWorkspaceID))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("task bearer = %d: %s", w.Code, w.Body)
		}
	})

	var runDetail struct {
		Commits []agentCommitReceiptView `json:"commits"`
	}
	w := getContextReceipt(t, authorRun, testUserID).Want(http.StatusOK)
	err = json.NewDecoder(w.Body).Decode(&runDetail)
	commits := runDetail.Commits
	if err != nil || len(commits) != 1 || commits[0].SHA != reviewHeadH || commits[0].Repository != "tevo-studio/"+f.repo {
		t.Fatalf("unexpected commit receipts: %+v, %v", commits, err)
	}
	const model = "claude-test-model"
	if err := testHandler.Queries.UpsertTaskContextReceipt(t.Context(), db.UpsertTaskContextReceiptParams{
		TaskID: parseUUID(authorRun), WorkspaceID: parseUUID(testWorkspaceID), IssueID: parseUUID(f.issueID),
		Receipt: []byte(`{"schema_version":1,"runtime":"claude","model":"` + model + `"}`),
	}); err != nil {
		t.Fatal(err)
	}
	dbfx.Cleanup(t, `DELETE FROM task_context_receipt WHERE task_id=$1`, authorRun)
	resolved := check(pr, pass, string(agentreview.StateSuccess), "PASS")
	if len(resolved.AuthorModels) != 1 || resolved.AuthorModels[0] != model {
		t.Fatalf("expected run model, got %v", resolved.AuthorModels)
	}
	self := *pass
	self.ReviewerName = "Receipt author (Multica)"
	check(pr, &self, string(agentreview.StateFailure), "also authored")
	wrongPR := pr
	wrongPR.RepoName += "-other"
	check(wrongPR, pass, string(agentreview.StateFailure), "lab unknown")
	source.authors = append(source.authors, "Tevo Studio")
	source.shas = append(source.shas, strings.Repeat("f", 40))
	check(pr, pass, string(agentreview.StateFailure), "lab unknown")
	source.authors, source.shas = source.authors[:1], source.shas[:1]
	other := dbfx.Agent(t, "Other receipt author", runtime)
	otherRun := run(other, runtime)
	for _, name := range []string{"amend", "squash"} {
		t.Run(name+" preserves earlier author", func(t *testing.T) {
			sha := strings.Repeat("3", 40)
			if name == "squash" {
				sha = strings.Repeat("2", 40)
			}
			fields := map[string]any{"task_id": otherRun, "repo_url": repo, "sha": sha, "sources": []string{reviewHeadH}}
			r := newDaemonTokenRequest(http.MethodPost, "/github/commit-receipts", fields, testWorkspaceID, daemonID)
			r = r.WithContext(middleware.WithDaemonTokenOwnerID(r.Context(), testUserID))
			w := httptest.NewRecorder()
			testHandler.ReportAgentCommitReceipt(w, withURLParam(r, "workspaceId", testWorkspaceID))
			if w.Code != http.StatusNoContent {
				t.Fatalf("rewrite receipt = %d: %s", w.Code, w.Body)
			}
			source.shas[0] = sha
			defer func() { source.shas[0] = reviewHeadH }()
			check(pr, &self, string(agentreview.StateFailure), "also authored")
		})
	}
	t.Run("unproved predecessor blocks review", func(t *testing.T) {
		sha := strings.Repeat("4", 40)
		fields := map[string]any{"task_id": otherRun, "repo_url": repo, "sha": sha, "sources": []string{strings.Repeat("f", 40)}}
		r := newDaemonTokenRequest(http.MethodPost, "/github/commit-receipts", fields, testWorkspaceID, daemonID)
		r = r.WithContext(middleware.WithDaemonTokenOwnerID(r.Context(), testUserID))
		w := httptest.NewRecorder()
		testHandler.ReportAgentCommitReceipt(w, withURLParam(r, "workspaceId", testWorkspaceID))
		if w.Code != http.StatusNoContent {
			t.Fatalf("rewrite receipt = %d: %s", w.Code, w.Body)
		}
		source.shas[0] = sha
		defer func() { source.shas[0] = reviewHeadH }()
		check(pr, pass, string(agentreview.StateFailure), "lab unknown")
	})
	report(repo, reviewHeadH, otherRun, daemonID, testWorkspaceID, http.StatusNoContent)
	check(pr, pass, string(agentreview.StateFailure), "lab unknown")
}
