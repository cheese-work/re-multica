package service

import (
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

func TestStuckWorkReviewRegressions(t *testing.T) {
	for _, tc := range []struct{ name, kind, want string }{
		{"red PR is not a recovery path", "red", "1 blocked and 0 in progress"},
		{"idle assignee needs follow-up", "agent", "Owner action: follow up with the assignee"},
		{"parked blocker strands dependent", "backlog", "1 blocked and 0 in progress"},
		{"running blocker can release dependent", "running", ""},
		{"unanswered question needs attention", "question", "1 blocked and 0 in progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFallbackFixture(t, false)
			f.now = time.Now().UTC().Truncate(time.Hour)
			stale := f.now.Add(-48 * time.Hour)
			ws := util.MustParseUUID(f.fx.WorkspaceID)
			issue := f.fx.Issue(t, "blocked work", testutil.Cols{"status": "blocked", "updated_at": stale, "last_activity_at": stale})
			if tc.kind == "red" {
				f.exec(`WITH pr AS (
                    INSERT INTO github_pull_request(workspace_id, installation_id, repo_owner, repo_name, pr_number,
                        title,state,html_url,pr_created_at,pr_updated_at,checks_rollup_state)
                    VALUES ($1, 1,'fixture','fixture',42,'Red PR','open','https://example.test/pull/42',$3,$3,'FAILURE')
                    RETURNING id)
                    INSERT INTO issue_pull_request(issue_id,pull_request_id) SELECT $2,id FROM pr`, ws, issue, stale)
			} else if tc.kind == "question" {
				f.fx.Comment(t, issue, "Owner decision needed", testutil.Cols{"question": testutil.Raw("'{}'::jsonb")})
			} else {
				status := "backlog"
				if tc.kind == "agent" {
					status = "blocked"
				}
				if tc.kind == "running" {
					status = "in_progress"
				}
				blocker := f.fx.Issue(t, "blocker", testutil.Cols{"status": status, "assignee_type": "agent", "assignee_id": f.agentID, "updated_at": stale, "last_activity_at": stale})
				f.exec(`INSERT INTO issue_blocker(workspace_id,issue_id,blocker_issue_id,created_by_type,created_by_id)
                    VALUES ($1,$2,$3,'member',$4)`, ws, issue, blocker, f.fx.UserID)
				if tc.kind == "running" {
					f.fx.Task(t, f.agentID, testutil.Cols{"runtime_id": f.runtimes[0], "issue_id": blocker, "status": "running"})
					// A recoverable wait also needs an owner and a deadline to
					// stay out of the incomplete-wait count.
					f.exec(`UPDATE issue SET assignee_type='agent', assignee_id=$2, due_date=$3 WHERE id=$1`,
						issue, f.agentID, f.now.AddDate(0, 0, 1).Format("2006-01-02"))
				}
			}
			f.exec("UPDATE issue SET updated_at=$2,last_activity_at=$2 WHERE id=$1", issue, stale)
			svc := IssueWakeupService{Tasks: f.svc}
			if err := svc.noticeStuckWork(t.Context(), ws, f.now); err != nil {
				t.Fatal(err)
			}
			var body string
			if err := f.pool.QueryRow(t.Context(), `SELECT coalesce(max(body),'') FROM inbox_item WHERE workspace_id=$1 AND type='stuck_work_digest'`, ws).Scan(&body); err != nil {
				t.Fatal(err)
			}
			if (tc.want == "" && body != "") || (tc.want != "" && !strings.Contains(body, tc.want)) {
				t.Fatalf("digest %q, want %q", body, tc.want)
			}
		})
	}
}
