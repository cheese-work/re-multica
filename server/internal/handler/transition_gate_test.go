package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/transitiongate"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Transition evidence gate (RC-343). With the workspace's
// transition_evidence_gate on, every write that moves an issue into a decision
// or acceptance status goes through one server check: a decision declares its
// kind, and its candidates (and self-hosted ones at acceptance) must carry
// passing checks for their current head. A refused write changes nothing. Off
// (the default), transitions behave as before. Acceptance of GitHub pull
// requests is in transition_evidence_deploy_test.go.

const gateTestHead = "1111111111111111111111111111111111111111"

func setTransitionGateForTest(t *testing.T, gate any) {
	t.Helper()
	var previous []byte
	dbfx.QueryRow(t, `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings = $1 WHERE id = $2`, previous, testWorkspaceID)
	})
	raw, _ := json.Marshal(gate)
	dbfx.Exec(t, `UPDATE workspace SET settings = COALESCE(settings, '{}'::jsonb) || jsonb_build_object('transition_evidence_gate', $2::jsonb) WHERE id = $1`, testWorkspaceID, string(raw))
}

func gateOn(t *testing.T) { setTransitionGateForTest(t, map[string]any{"enabled": true}) }

// linkCandidatePRForTest links a PR in state whose head is gateTestHead and
// whose checks snapshot was taken on snapshotHead with the given rollup.
func linkCandidatePRForTest(t *testing.T, issueID, state, snapshotHead, rollup string) {
	t.Helper()
	ctx := context.Background()
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	repo := "gate-" + workflowTestSuffix()
	pr, err := testHandler.Queries.UpsertGitHubPullRequest(ctx, db.UpsertGitHubPullRequestParams{
		WorkspaceID: parseUUID(testWorkspaceID), InstallationID: 1, RepoOwner: "acme", RepoName: repo,
		PrNumber: 7, Title: "candidate", State: state, HtmlUrl: "https://github.com/acme/" + repo + "/pull/7",
		PrCreatedAt: now, PrUpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("upsert pr: %v", err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		testPool.Exec(bg, `DELETE FROM issue_pull_request WHERE pull_request_id = $1`, pr.ID)
		testPool.Exec(bg, `DELETE FROM github_pull_request WHERE id = $1`, pr.ID)
	})
	dbfx.Exec(t, `UPDATE github_pull_request SET head_sha = $2, snapshot_head_sha = $3, checks_rollup_state = NULLIF($4, '') WHERE id = $1`, pr.ID, gateTestHead, snapshotHead, rollup)
	if _, err := testHandler.Queries.LinkIssueToPullRequest(ctx, db.LinkIssueToPullRequestParams{IssueID: parseUUID(issueID), PullRequestID: pr.ID}); err != nil {
		t.Fatalf("link: %v", err)
	}
}

// linkVCSCandidateForTest links a self-hosted PR whose head is gateTestHead.
// Commit statuses are stored per sha, so statusSHA decides whether they belong
// to the current head; states are the normalized state of each status row.
func linkVCSCandidateForTest(t *testing.T, issueID, statusSHA string, states ...string) {
	t.Helper()
	var conn, prID string
	dbfx.QueryRow(t, `SELECT gen_random_uuid()::text`).Scan(&conn)
	dbfx.QueryRow(t, `INSERT INTO vcs_pull_request (workspace_id, connection_id, provider, repo_owner, repo_name, pr_number, title, state, html_url, head_sha, pr_created_at, pr_updated_at)
		VALUES ($1, $2, 'forgejo', 'acme', $3, 7, 'candidate', 'open', $4, $5, now(), now()) RETURNING id`,
		testWorkspaceID, conn, "vcs-"+workflowTestSuffix(), "https://git.example.test/acme/vcs/pulls/7", gateTestHead).Scan(&prID)
	dbfx.Exec(t, `INSERT INTO issue_vcs_pull_request (issue_id, pull_request_id) VALUES ($1, $2)`, issueID, prID)
	for i, state := range states {
		dbfx.Exec(t, `INSERT INTO vcs_commit_status (connection_id, sha, context, state) VALUES ($1, $2, $3, $4)`, conn, statusSHA, "ci/"+string(rune('a'+i)), state)
	}
	t.Cleanup(func() {
		bg := context.Background()
		testPool.Exec(bg, `DELETE FROM issue_vcs_pull_request WHERE pull_request_id = $1`, prID)
		testPool.Exec(bg, `DELETE FROM vcs_pull_request WHERE id = $1`, prID)
		testPool.Exec(bg, `DELETE FROM vcs_commit_status WHERE connection_id = $1`, conn)
	})
}

func issueRevisionForTest(t *testing.T, issueID string) (rev int64) {
	t.Helper()
	dbfx.QueryRow(t, `SELECT revision FROM issue WHERE id = $1`, issueID).Scan(&rev)
	return rev
}

func wantGateRefusal(t *testing.T, resp *testutil.Response, code string) {
	t.Helper()
	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 (%s): %s", resp.Code, code, resp.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(resp.Body.Bytes(), &body)
	if hint, _ := body["hint"].(string); body["code"] != code || strings.TrimSpace(hint) == "" {
		t.Fatalf("refusal = %v, want code %s with a fix hint", body, code)
	}
}

func TestTransitionGateRefusesStaleCandidateAtomically(t *testing.T) {
	seedTestCatalog(t)
	createTestCustomStatus(t, "pilot_accept", "started")
	createTestCustomStatus(t, "cheese_decision", "started")
	agent := seededReadyAgentID(t)
	project := createWorkflowTestProject(t, "Gate handoff "+workflowTestSuffix())
	setColumnHandoff(t, project, "cheese_decision", handToAgent(agent, "Preview the candidate.")).Want(http.StatusOK)
	gateOn(t)
	preview := map[string]any{"status": "cheese_decision", "decision_kind": "gate2_preview"}

	cases := []struct{ name, snapshot, rollup, code string }{
		{"stale snapshot", "2222222222222222222222222222222222222222", "SUCCESS", "candidate_stale"},
		{"no snapshot", "", "", "candidate_unknown"},
		{"checks not green", gateTestHead, "PENDING", "candidate_checks_not_green"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue := dbfx.Issue(t, "gate "+tc.name, testutil.Cols{"project_id": project, "status": "in_progress"})
			linkCandidatePRForTest(t, issue, "open", tc.snapshot, tc.rollup)
			before := issueRevisionForTest(t, issue)
			wantGateRefusal(t, updateIssueForTest(t, issue, preview), tc.code)
			status, assigneeType, _ := issueStatusAndAssignee(t, issue)
			if status != "in_progress" || assigneeType != "" || issueRevisionForTest(t, issue) != before {
				t.Fatalf("refused write changed the issue: status=%s assignee=%s", status, assigneeType)
			}
			if n := len(issueTasksForTest(t, issue)); n != 0 {
				t.Fatalf("refused write queued %d runs", n)
			}
		})
	}

	t.Run("matching green candidate is accepted and hands off", func(t *testing.T) {
		issue := dbfx.Issue(t, "gate valid", testutil.Cols{"project_id": project, "status": "in_progress"})
		linkCandidatePRForTest(t, issue, "open", gateTestHead, "SUCCESS")
		recordGatePreviewForTest(t, issue)
		updateIssueForTest(t, issue, preview).Want(http.StatusOK)
		if status, assigneeType, _ := issueStatusAndAssignee(t, issue); status != "cheese_decision" || assigneeType != "agent" {
			t.Fatalf("status/assignee = %s/%s, want cheese_decision handed to the agent", status, assigneeType)
		}
	})

	t.Run("batch writes skip the refused issue", func(t *testing.T) {
		issue := dbfx.Issue(t, "gate batch", testutil.Cols{"project_id": project, "status": "in_progress"})
		linkCandidatePRForTest(t, issue, "open", "", "")
		req := newRequest(http.MethodPost, "/api/issues/batch?workspace_id="+testWorkspaceID, map[string]any{
			"issue_ids": []string{issue}, "updates": map[string]any{"status": "pilot_accept"},
		})
		testutil.Call(t, testHandler.BatchUpdateIssues, req)
		if status, _, _ := issueStatusAndAssignee(t, issue); status != "in_progress" {
			t.Fatalf("batch moved the issue to %s past the gate", status)
		}
	})
}

// Acceptance ignores issues without any PR links, but validates linked work.
func TestTransitionGateAcceptanceWithoutPullRequests(t *testing.T) {
	gateOn(t)
	issue := dbfx.Issue(t, "no code delivery", testutil.Cols{"status": "in_progress"})
	updateIssueForTest(t, issue, map[string]any{"status": "done"}).Want(http.StatusOK)
}

func TestTransitionGateAcceptanceRepositoryScope(t *testing.T) {
	issue := dbfx.Issue(t, "scoped delivery", testutil.Cols{"status": "in_progress"})
	linkCandidatePRForTest(t, issue, "open", gateTestHead, "SUCCESS")
	setTransitionGateForTest(t, map[string]any{"enabled": true, "repository": "acme/other"})
	updateIssueForTest(t, issue, map[string]any{"status": "done"}).Want(http.StatusOK)
	updateIssueForTest(t, issue, map[string]any{"status": "in_progress"}).Want(http.StatusOK)

	dbfx.Exec(t, `UPDATE github_pull_request SET repo_name = $2
		WHERE id IN (SELECT pull_request_id FROM issue_pull_request WHERE issue_id = $1)`, issue, "OtHeR")
	linkCandidatePRForTest(t, issue, "open", gateTestHead, "SUCCESS")
	wantGateRefusal(t, updateIssueForTest(t, issue, map[string]any{"status": "done"}), "pull_request_not_merged")
	dbfx.Exec(t, `UPDATE github_pull_request SET state = 'merged', delivery_class = 'none'
		WHERE repo_name = 'OtHeR' AND id IN (SELECT pull_request_id FROM issue_pull_request WHERE issue_id = $1)`, issue)
	updateIssueForTest(t, issue, map[string]any{"status": "done"}).Want(http.StatusOK)
	updateIssueForTest(t, issue, map[string]any{"status": "in_progress"}).Want(http.StatusOK)
	dbfx.Exec(t, `UPDATE github_pull_request SET state = 'open'
		WHERE repo_name = 'OtHeR' AND id IN (SELECT pull_request_id FROM issue_pull_request WHERE issue_id = $1)`, issue)
	setTransitionGateForTest(t, map[string]any{"enabled": false, "repository": "acme/other"})
	updateIssueForTest(t, issue, map[string]any{"status": "done"}).Want(http.StatusOK)
}

func TestTransitionGateScopedDecisionsKeepTheirKind(t *testing.T) {
	seedTestCatalog(t)
	createTestCustomStatus(t, "cheese_decision", "started")
	setTransitionGateForTest(t, map[string]any{"enabled": true, "repository": "acme/scoped"})
	issue := dbfx.Issue(t, "scoped decision", testutil.Cols{"status": "in_progress"})
	wantGateRefusal(t, updateIssueForTest(t, issue, map[string]any{"status": "cheese_decision"}), "decision_kind_required")
	preview := map[string]any{"status": "cheese_decision", "decision_kind": "gate2_preview"}
	wantGateRefusal(t, updateIssueForTest(t, issue, preview), "candidate_missing")
	linkCandidatePRForTest(t, issue, "open", "", "")
	updateIssueForTest(t, issue, preview).Want(http.StatusOK)
}

func TestTransitionGateBulkAcceptanceUsesRepositoryScope(t *testing.T) {
	project := createWorkflowTestProject(t, "Scoped bulk "+workflowTestSuffix())
	issue := dbfx.Issue(t, "scoped bulk", testutil.Cols{"project_id": project, "status": "in_progress"})
	linkCandidatePRForTest(t, issue, "open", gateTestHead, "SUCCESS")
	setTransitionGateForTest(t, map[string]any{"enabled": true, "repository": "acme/bulk"})
	check := func() error {
		return transitiongate.CheckBulk(t.Context(), testHandler.Queries, parseUUID(testWorkspaceID),
			[]pgtype.UUID{parseUUID(project)}, "in_progress", "done")
	}
	if err := check(); err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, `UPDATE github_pull_request SET repo_name = 'bulk'
		WHERE id IN (SELECT pull_request_id FROM issue_pull_request WHERE issue_id = $1)`, issue)
	if err := check(); err == nil {
		t.Fatal("bulk acceptance allowed a scoped issue")
	}
}

func TestTransitionGateAcceptanceNeedsACandidate(t *testing.T) {
	seedTestCatalog(t)
	createTestCustomStatus(t, "pilot_accept", "started")
	gateOn(t)
	otherSHA := "2222222222222222222222222222222222222222"
	cases := []struct {
		name, code string
		link       func(t *testing.T, issue string)
	}{
		{"only a closed pull request", "candidate_missing", func(t *testing.T, i string) { linkCandidatePRForTest(t, i, "closed", gateTestHead, "SUCCESS") }},
		{"self-hosted without statuses", "candidate_unknown", func(t *testing.T, i string) { linkVCSCandidateForTest(t, i, gateTestHead) }},
		{"self-hosted statuses on an old head", "candidate_unknown", func(t *testing.T, i string) { linkVCSCandidateForTest(t, i, otherSHA, "passed") }},
		{"self-hosted failing status", "candidate_checks_not_green", func(t *testing.T, i string) { linkVCSCandidateForTest(t, i, gateTestHead, "passed", "failed") }},
		{"self-hosted pending status", "candidate_checks_not_green", func(t *testing.T, i string) { linkVCSCandidateForTest(t, i, gateTestHead, "pending") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue := dbfx.Issue(t, "gate accept "+tc.name, testutil.Cols{"status": "in_progress"})
			tc.link(t, issue)
			before := issueRevisionForTest(t, issue)
			for _, target := range []string{"pilot_accept", "done"} {
				wantGateRefusal(t, updateIssueForTest(t, issue, map[string]any{"status": target}), tc.code)
			}
			if status, _, _ := issueStatusAndAssignee(t, issue); status != "in_progress" || issueRevisionForTest(t, issue) != before {
				t.Fatalf("refused write changed the issue: status=%s", status)
			}
		})
	}
	t.Run("self-hosted with passing statuses on the current head is accepted", func(t *testing.T) {
		issue := dbfx.Issue(t, "gate accept vcs", testutil.Cols{"status": "in_progress"})
		linkVCSCandidateForTest(t, issue, gateTestHead, "passed", "passed")
		updateIssueForTest(t, issue, map[string]any{"status": "pilot_accept"}).Want(http.StatusOK)
	})
	t.Run("an accepted GitHub merge next to a stale self-hosted one is refused", func(t *testing.T) {
		issue := dbfx.Issue(t, "gate accept mixed", testutil.Cols{"status": "in_progress"})
		linkCandidatePRForTest(t, issue, "merged", gateTestHead, "SUCCESS")
		dbfx.Exec(t, `UPDATE github_pull_request SET delivery_class = 'none'
			WHERE id IN (SELECT pull_request_id FROM issue_pull_request WHERE issue_id = $1)`, issue)
		linkVCSCandidateForTest(t, issue, otherSHA, "passed")
		wantGateRefusal(t, updateIssueForTest(t, issue, map[string]any{"status": "pilot_accept"}), "candidate_unknown")
	})
}

func TestTransitionGateDecisionKinds(t *testing.T) {
	seedTestCatalog(t)
	createTestCustomStatus(t, "cheese_decision", "started")
	gateOn(t)
	decide := func(t *testing.T, kind string) (*testutil.Response, string) {
		issue := dbfx.Issue(t, "gate decision "+kind, testutil.Cols{"status": "in_progress"})
		linkCandidatePRForTest(t, issue, "open", "", "")
		body := map[string]any{"status": "cheese_decision"}
		if kind != "" {
			body["decision_kind"] = kind
		}
		return updateIssueForTest(t, issue, body), issue
	}

	t.Run("a decision without a kind is refused", func(t *testing.T) {
		resp, _ := decide(t, "")
		wantGateRefusal(t, resp, "decision_kind_required")
	})
	t.Run("an unknown kind is refused", func(t *testing.T) {
		resp, _ := decide(t, "ship_it")
		resp.Want(http.StatusBadRequest)
	})
	for _, kind := range []string{"gate1_design", "risk"} {
		t.Run(kind+" needs no pull request evidence", func(t *testing.T) {
			resp, issue := decide(t, kind)
			resp.Want(http.StatusOK)
			if status, _, _ := issueStatusAndAssignee(t, issue); status != "cheese_decision" {
				t.Fatalf("status = %s, want cheese_decision", status)
			}
		})
	}
	t.Run("gate2_preview needs a current candidate", func(t *testing.T) {
		resp, _ := decide(t, "gate2_preview")
		wantGateRefusal(t, resp, "candidate_unknown")
	})
	t.Run("gate2_preview without any pull request is refused", func(t *testing.T) {
		issue := dbfx.Issue(t, "gate decision no pr", testutil.Cols{"status": "in_progress"})
		wantGateRefusal(t, updateIssueForTest(t, issue, map[string]any{"status": "cheese_decision", "decision_kind": "gate2_preview"}), "candidate_missing")
	})
	t.Run("creating an issue in a decision status is refused", func(t *testing.T) {
		req := newRequest("POST", "/api/issues?workspace_id="+testWorkspaceID, map[string]any{"title": "gate create", "status": "cheese_decision"})
		wantGateRefusal(t, testutil.Call(t, testHandler.CreateIssue, req), "decision_kind_required")
	})
}

func TestTransitionGateCoversPRAutoComplete(t *testing.T) {
	seedTestCatalog(t)
	setWorkspacePRMergeStatusForTest(t, "done")
	gateOn(t)
	issue := dbfx.Issue(t, "gate auto-complete", testutil.Cols{"status": "in_review"})
	linkCandidatePRForTest(t, issue, "merged", "2222222222222222222222222222222222222222", "SUCCESS")
	testHandler.maybeAutoCompleteIssue(context.Background(), parseUUID(testWorkspaceID), parseUUID(issue), nil)
	if status, _, _ := issueStatusAndAssignee(t, issue); status != "in_review" {
		t.Fatalf("merge automation moved the issue to %s on a stale candidate", status)
	}
}

func TestTransitionGateOffKeepsExistingBehavior(t *testing.T) {
	seedTestCatalog(t)
	createTestCustomStatus(t, "cheese_decision", "started")
	gateOn(t)
	// Rollback: turning the setting off restores the previous behavior.
	setTransitionGateForTest(t, map[string]any{"enabled": false})
	issue := dbfx.Issue(t, "gate off", testutil.Cols{"status": "in_progress"})
	linkCandidatePRForTest(t, issue, "open", "", "")
	updateIssueForTest(t, issue, map[string]any{"status": "cheese_decision"}).Want(http.StatusOK)
	updateIssueForTest(t, issue, map[string]any{"status": "done"}).Want(http.StatusOK)

	setWorkspacePRMergeStatusForTest(t, "done")
	merged := dbfx.Issue(t, "gate off auto-complete", testutil.Cols{"status": "in_review"})
	linkCandidatePRForTest(t, merged, "merged", "", "")
	testHandler.maybeAutoCompleteIssue(context.Background(), parseUUID(testWorkspaceID), parseUUID(merged), nil)
	if status, _, _ := issueStatusAndAssignee(t, merged); status != "done" {
		t.Fatalf("gate off: merge automation left the issue in %s", status)
	}
}

// A typo in the setting is refused, so it cannot leave the gate silently off;
// the valid shape, including turning it off again, is accepted.
func TestTransitionGateSettingIsValidated(t *testing.T) {
	var previous []byte
	dbfx.QueryRow(t, `SELECT settings FROM workspace WHERE id = $1`, testWorkspaceID).Scan(&previous)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings = $1 WHERE id = $2`, previous, testWorkspaceID)
	})
	patch := func(gate any) *testutil.Response {
		req := newRequest(http.MethodPatch, "/api/workspaces/"+testWorkspaceID, map[string]any{
			"settings": map[string]any{"transition_evidence_gate": gate},
		})
		return testutil.Call(t, testHandler.UpdateWorkspace, withURLParam(req, "id", testWorkspaceID))
	}
	patch(map[string]any{"enable": true}).Want(http.StatusBadRequest)
	patch("on").Want(http.StatusBadRequest)
	patch(map[string]any{"enabled": true, "repository": "all"}).Want(http.StatusBadRequest)
	patch(map[string]any{"enabled": true, "repository": "acme/work"}).Want(http.StatusOK)
	patch(map[string]any{"enabled": true, "acceptance_statuses": []string{"done"}}).Want(http.StatusOK)
	patch(map[string]any{"enabled": false}).Want(http.StatusOK)
}

func TestTransitionGateSwitchPreservesWorkspaceSettings(t *testing.T) {
	setTransitionGateForTest(t, map[string]any{"enabled": false, "acceptance_statuses": []string{"done"}})
	dbfx.Exec(t, `UPDATE workspace SET settings = settings || '{"runtime_capacity_spill_observe":true}' WHERE id = $1`, testWorkspaceID)
	update := func(gate map[string]any) *testutil.Response {
		req := newRequest(http.MethodPatch, "/api/workspaces/"+testWorkspaceID, map[string]any{"transition_evidence_gate": gate})
		return testutil.Call(t, testHandler.UpdateWorkspace, withURLParam(req, "id", testWorkspaceID))
	}
	update(map[string]any{"enabled": true}).Want(http.StatusBadRequest)
	for _, enabled := range []bool{true, true, false} {
		gate := map[string]any{"enabled": enabled}
		if enabled {
			gate["repository"] = "acme/work"
		}
		resp := update(gate).Want(http.StatusOK)
		var ws struct {
			Settings struct {
				Observe bool `json:"runtime_capacity_spill_observe"`
				Gate    struct {
					Enabled    bool     `json:"enabled"`
					Repository string   `json:"repository"`
					Statuses   []string `json:"acceptance_statuses"`
				} `json:"transition_evidence_gate"`
			}
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &ws); err != nil {
			t.Fatal(err)
		}
		saved := ws.Settings.Gate
		if saved.Enabled != enabled || saved.Repository != "acme/work" || len(saved.Statuses) != 1 ||
			saved.Statuses[0] != "done" || !ws.Settings.Observe {
			t.Fatalf("saved settings after enabled=%t: %+v", enabled, ws.Settings)
		}
	}
}

// A gated in_review must skip the Qoder status move, not roll back the run.
func TestTransitionGateDoesNotRollBackQoderCompletion(t *testing.T) {
	setTransitionGateForTest(t, map[string]any{"enabled": true, "decision_statuses": []string{"in_review"}})
	runtimeID := dbfx.Runtime(t, "gated qoder runtime", testutil.Cols{"provider": "qoder_cloud"})
	agentID := dbfx.Agent(t, "gated qoder agent", runtimeID)
	issueID := dbfx.Issue(t, "gated qoder run", testutil.Cols{"status": "todo", "assignee_type": "agent", "assignee_id": agentID})
	taskID := dbfx.Task(t, agentID, testutil.Cols{"issue_id": issueID, "runtime_id": runtimeID, "status": "dispatched", "dispatched_at": time.Now().UTC()})
	if _, err := testHandler.TaskService.StartTask(context.Background(), parseUUID(taskID)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := testHandler.TaskService.CompleteTaskWithTransition(context.Background(), parseUUID(taskID), []byte(`{"output":"done"}`), "", "", "", false, "", ""); err != nil {
		t.Fatalf("completion: %v", err)
	}
	var taskStatus string
	dbfx.QueryRow(t, `SELECT status FROM agent_task_queue WHERE id = $1`, taskID).Scan(&taskStatus)
	if got := issueStatusOf(t, issueID); taskStatus != "completed" || got != "in_progress" {
		t.Fatalf("task = %q, issue = %q, want completed and in_progress", taskStatus, got)
	}
}

// An open question parks the issue in cheese_decision. Answering it puts the
// issue back, which must not re-enter acceptance on evidence gone stale: here
// a self-hosted head that moved past its statuses.
func TestTransitionGateCoversQuestionRestore(t *testing.T) {
	seedTestCatalog(t)
	createTestCustomStatus(t, "pilot_accept", "started")
	gateOn(t)

	const stale = "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name, head, restored string
		acceptance           []string
	}{
		{"candidate still current", gateTestHead, "pilot_accept", nil},
		{"candidate went stale", stale, "in_progress", nil},
		{"fallback gated too", stale, "cheese_decision", []string{"pilot_accept", "in_progress"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.acceptance != nil {
				setTransitionGateForTest(t, map[string]any{"enabled": true, "acceptance_statuses": tc.acceptance})
			}
			defineCheeseDecision(t)
			f := newSupplementFixture(t, "claude", "running", false)
			dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE issue_id = $1`, f.issueID)
			dbfx.Exec(t, `UPDATE issue SET status = 'pilot_accept' WHERE id = $1`, f.issueID)
			linkVCSCandidateForTest(t, f.issueID, gateTestHead, "passed")

			body := exportQuestionBody(f.triggerID)
			body["question"].(map[string]any)["decision_kind"] = "risk"
			question := postAgentComment(t, f.issueID, f.agentID, f.taskID, body)
			if got := issueStatusOf(t, f.issueID); got != "cheese_decision" {
				t.Fatalf("after the question the issue is %q, want cheese_decision", got)
			}
			dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, f.taskID)
			dbfx.Exec(t, `UPDATE vcs_pull_request SET head_sha = $2
				WHERE id IN (SELECT pull_request_id FROM issue_vcs_pull_request WHERE issue_id = $1)`, f.issueID, tc.head)

			answerExportQuestion(t, question.ID).Want(http.StatusCreated)
			if got := issueStatusOf(t, f.issueID); got != tc.restored {
				t.Fatalf("after the answer the issue is %q, want %q", got, tc.restored)
			}
		})
	}
}
