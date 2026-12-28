package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// fingerprintCase is one issue with a repeating timer that already ran once.
type fingerprintCase struct {
	principalFixture
	s            *IssueWakeupService
	issue, agent string
	id           pgtype.UUID
}

func (c fingerprintCase) pr(t *testing.T, over ...testutil.Cols) string {
	t.Helper()
	cols := testutil.Cols{"workspace_id": c.WorkspaceID, "installation_id": 1, "repo_owner": "o", "repo_name": "r", "pr_number": 1, "title": "pr",
		"state": "open", "html_url": "https://example.test/pr", "pr_created_at": testutil.Raw("now()"), "pr_updated_at": testutil.Raw("now()"),
		"head_sha": "h1", "snapshot_head_sha": "h1", "snapshot_fetched_at": testutil.Raw("now()"), "checks_rollup_state": "PENDING",
		"api_mergeable": "MERGEABLE", "api_merge_state_status": "BLOCKED"}
	for _, o := range over {
		for k, v := range o {
			cols[k] = v
		}
	}
	id := c.Insert(t, "github_pull_request", cols)
	c.InsertNoID(t, "issue_pull_request", testutil.Cols{"issue_id": c.issue, "pull_request_id": id}, "issue_id=$1", c.issue)
	return id
}

func (c fingerprintCase) fires(t *testing.T, id pgtype.UUID) bool {
	t.Helper()
	before := wakeRuns(t, c.principalFixture, id)
	wakeTick(t, c.principalFixture, c.s, id)
	started := wakeRuns(t, c.principalFixture, id) > before
	finishWakeupRuns(t, c.principalFixture, id)
	return started
}

func newFingerprintCase(t *testing.T) fingerprintCase {
	t.Helper()
	f, s, issue, agent := conditionFixture(t)
	f.Exec(t, `UPDATE workspace SET settings = jsonb_set(COALESCE(settings, '{}'), '{dispatch}', '{"unchanged": true}') WHERE id = $1`, f.WorkspaceID)
	return fingerprintCase{principalFixture: f, s: s, issue: util.UUIDToString(issue), agent: agent}
}

// A repeating timer runs again when something it may wait for changed since the
// agent's last run, although nobody commented. Each case first shows that the
// timer is declined while nothing changed.
func TestRunAdmissionUnchangedSeesWhatATimerWaitsFor(t *testing.T) {
	setPR := func(set string) func(*testing.T, fingerprintCase, string) {
		return func(t *testing.T, c fingerprintCase, pr string) {
			c.Exec(t, `UPDATE github_pull_request SET `+set+` WHERE id = $1`, pr)
		}
	}
	// A closed one: an open pull request always runs, whatever is stored.
	withPR := func(t *testing.T, c fingerprintCase) string { return c.pr(t, testutil.Cols{"state": "closed"}) }
	other := func(cols testutil.Cols) func(*testing.T, fingerprintCase) string {
		return func(t *testing.T, c fingerprintCase) string {
			for k, v := range cols {
				if v == "SELF" {
					cols[k] = c.issue
				}
			}
			return c.Issue(t, "other", cols)
		}
	}
	setIssue := func(t *testing.T, c fingerprintCase, id string) {
		c.Exec(t, `UPDATE issue SET status = 'in_review' WHERE id = $1`, id)
	}
	for _, tc := range []struct {
		name   string
		setup  func(*testing.T, fingerprintCase) string
		change func(*testing.T, fingerprintCase, string)
	}{
		{"pr new head", withPR, setPR(`head_sha = 'h2', snapshot_head_sha = 'h2'`)},
		{"pr checks finished", withPR, setPR(`checks_rollup_state = 'SUCCESS'`)},
		{"pr merge state after a review", withPR, setPR(`api_merge_state_status = 'CLEAN'`)},
		{"pr merged", withPR, setPR(`state = 'merged'`)},
		{"pr conflict", withPR, setPR(`api_mergeable = 'CONFLICTING'`)},
		{"pr deployed", func(t *testing.T, c fingerprintCase) string { return c.pr(t, testutil.Cols{"state": "merged"}) },
			setPR(`deployments = '{"live": {"sha": "m1", "included": true}}'`)},
		{"pr linked", func(*testing.T, fingerprintCase) string { return "" }, func(t *testing.T, c fingerprintCase, _ string) { c.pr(t) }},
		{"self-hosted pr merged", func(t *testing.T, c fingerprintCase) string {
			id := c.Insert(t, "vcs_pull_request", testutil.Cols{"workspace_id": c.WorkspaceID, "connection_id": testutil.Raw("gen_random_uuid()"), "repo_owner": "o",
				"repo_name": "r", "pr_number": 1, "title": "pr", "state": "closed", "html_url": "https://example.test/pr",
				"pr_created_at": testutil.Raw("now()"), "pr_updated_at": testutil.Raw("now()")})
			c.InsertNoID(t, "issue_vcs_pull_request", testutil.Cols{"issue_id": c.issue, "pull_request_id": id}, "issue_id=$1", c.issue)
			return id
		}, func(t *testing.T, c fingerprintCase, id string) {
			c.Exec(t, `UPDATE vcs_pull_request SET state = 'merged' WHERE id = $1`, id)
		}},
		{"sub-issue status", other(testutil.Cols{"parent_issue_id": "SELF", "status": "in_progress"}), setIssue},
		{"blocker status", func(t *testing.T, c fingerprintCase) string {
			id := c.Issue(t, "blocker", testutil.Cols{"status": "in_progress"})
			c.InsertNoID(t, "issue_blocker", testutil.Cols{"workspace_id": c.WorkspaceID, "issue_id": c.issue, "blocker_issue_id": id,
				"created_by_type": "member", "created_by_id": c.UserID}, "issue_id=$1", c.issue)
			return id
		}, setIssue},
		{"own question dismissed", func(t *testing.T, c fingerprintCase) string {
			return c.Comment(t, c.issue, "which one?", testutil.Cols{"author_type": "agent", "author_id": c.agent, "question": `{"prompt": "which one?"}`})
		}, func(t *testing.T, c fingerprintCase, id string) {
			c.Exec(t, `UPDATE comment SET question_answered_at = now(), updated_at = now() WHERE id = $1`, id)
		}},
		{"another agent's run ended", func(t *testing.T, c fingerprintCase) string {
			return c.Agent(t, "worker", c.Runtime(t, "worker runtime"))
		}, func(t *testing.T, c fingerprintCase, worker string) {
			c.Task(t, worker, testutil.Cols{"issue_id": c.issue, "status": "failed", "completed_at": testutil.Raw("now()")})
		}},
		{"issue property", func(*testing.T, fingerprintCase) string { return "" }, func(t *testing.T, c fingerprintCase, _ string) {
			c.Exec(t, `UPDATE issue SET properties = '{"p": "yes"}' WHERE id = $1`, c.issue)
		}},
		{"issue label", func(t *testing.T, c fingerprintCase) string {
			return c.Insert(t, "issue_label", testutil.Cols{"workspace_id": c.WorkspaceID, "name": "ready " + c.issue, "color": "#112233"})
		}, func(t *testing.T, c fingerprintCase, label string) {
			c.InsertNoID(t, "issue_to_label", testutil.Cols{"issue_id": c.issue, "label_id": label}, "issue_id=$1", c.issue)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newFingerprintCase(t)
			ref := tc.setup(t, c)
			w := wakeCreate(t, c.principalFixture, c.s, parseTestUUID(t, c.issue), WakeupInput{AgentID: c.agent, Kind: "every", IntervalSeconds: 3600, Instruction: "Check"})
			if !c.fires(t, w.ID) {
				t.Fatal("first firing started no run")
			}
			if c.fires(t, w.ID) {
				t.Fatal("control: a firing with nothing new started a run")
			}
			tc.change(t, c, ref)
			if !c.fires(t, w.ID) {
				t.Fatal("firing after the change was declined")
			}
		})
	}
}

// Reviews and review comments are not stored, so an open pull request can change
// with every stored field the same: a repeating timer on it always runs.
func TestRunAdmissionUnchangedNeverDeclinesAnOpenPullRequest(t *testing.T) {
	for _, tc := range []struct {
		state    string
		declined bool
	}{{"open", false}, {"draft", false}, {"merged", true}, {"closed", true}} {
		t.Run(tc.state, func(t *testing.T) {
			c := newFingerprintCase(t)
			c.pr(t, testutil.Cols{"state": tc.state})
			w := wakeCreate(t, c.principalFixture, c.s, parseTestUUID(t, c.issue), WakeupInput{AgentID: c.agent, Kind: "every", IntervalSeconds: 3600, Instruction: "Check"})
			if !c.fires(t, w.ID) {
				t.Fatal("first firing started no run")
			}
			if declined := !c.fires(t, w.ID); declined != tc.declined {
				t.Fatalf("firing with nothing new stored: declined = %v, want %v", declined, tc.declined)
			}
		})
	}
}

// A one-time timer and a timeout never fire again, so a decline would end the
// wait with nobody left to follow up. Only a repeating timer can be declined.
func TestRunAdmissionUnchangedNeverEndsAWait(t *testing.T) {
	in := func(c fingerprintCase, kind string) WakeupInput {
		if kind == "at" {
			at := time.Now().Add(time.Hour)
			return WakeupInput{AgentID: c.agent, Kind: "at", At: &at, Instruction: "Check"}
		}
		return WakeupInput{AgentID: c.agent, Kind: "event", EventTypes: []string{"issue.status_changed"}, Instruction: "Check", ExpiresInSeconds: 3600, OnTimeout: "wake"}
	}
	for _, kind := range []string{"at", "timeout"} {
		t.Run(kind, func(t *testing.T) {
			c := newFingerprintCase(t)
			for i := range 2 { // the first run registers the same wait again
				w := wakeCreate(t, c.principalFixture, c.s, parseTestUUID(t, c.issue), in(c, kind))
				if kind == "timeout" {
					c.Exec(t, `UPDATE issue_wakeup SET expires_at = now() - interval '1 second' WHERE id = $1`, w.ID)
				}
				if !c.fires(t, w.ID) {
					t.Fatalf("firing %d was declined and the rule ended", i+1)
				}
			}
		})
	}
}
