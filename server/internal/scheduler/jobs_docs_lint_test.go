package scheduler

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/doclint"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestDocsLintSchedule(t *testing.T) {
	if job, err := DocsLintJob(nil, "", "", "", ""); job != nil || err != nil {
		t.Fatalf("job must default to disabled: %v", err)
	}
	if job, err := DocsLintJob(nil, uuid.NewString(), "", "", ""); job != nil || err == nil {
		t.Fatal("partial configuration must fail closed")
	}
	ctx := context.Background()
	due := time.Date(2027, 1, 3, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		now, previous time.Time
		want          []time.Time
	}{
		{due.Add(-time.Second), time.Time{}, nil},
		{due, time.Time{}, []time.Time{due}},
		{due.Add(time.Hour), time.Time{}, []time.Time{due}},
		{due.Add(time.Hour), due, nil},
		{due.Add(24 * time.Hour), due, []time.Time{due.Add(24 * time.Hour)}},
		{due.Add(16 * time.Hour), due, nil}, // The next ICT day before 08:00.
	} {
		got, err := docsLintPlans(ctx, Scope{}, tc.now, LatestPlanInfo{PlanTime: tc.previous})
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("at %v with history %v, got %v (%v), want %v", tc.now, tc.previous, got, err, tc.want)
		}
	}
}

func TestDocsLintObservation(t *testing.T) {
	pool := integrationPool(t)
	ctx := context.Background()
	f := testutil.New(pool, "", uuid.NewString())
	f.WorkspaceID = f.Workspace(t, "Docs lint fixture", "docs-lint-"+uuid.NewString())
	issue := f.Issue(t, "Docs lint report")
	f.Cleanup(t, "DELETE FROM sys_cron_executions WHERE job_name = $1 AND scope_id = $2", docsLintJob, issue)
	f.Cleanup(t, "DELETE FROM comment WHERE issue_id = $1", issue)

	wakeup := f.Insert(t, "issue_wakeup", testutil.Cols{
		"id": uuid.NewString(), "workspace_id": f.WorkspaceID, "issue_id": issue,
		"agent_id": uuid.NewString(), "created_by": f.UserID, "instruction": "Observe comments",
		"kind": "event", "mode": "continuous", "event_types": []string{"comment.created", "issue.updated"},
	})
	f.Cleanup(t, "DELETE FROM issue_wakeup_receipt WHERE wakeup_id = $1", wakeup)

	folder := f.Insert(t, "doc_folder", testutil.Cols{"workspace_id": f.WorkspaceID,
		"title": "Evidence", "created_by_type": "member", "created_by_id": f.UserID})
	addDoc := func(workspace, title, scope string, folderID, project any) string {
		t.Helper()
		return f.Insert(t, "doc", testutil.Cols{
			"workspace_id": workspace, "title": title, "visibility": scope, "folder_id": folderID, "project_id": project,
			"owner_id": func() any {
				if scope == "private" {
					return f.UserID
				}
				return nil
			}(),
			"created_by_type": "member", "created_by_id": f.UserID,
			"updated_by_type": "member", "updated_by_id": f.UserID,
			"content": "Phụ trách · Verified 01/02",
		})
	}
	addDoc(f.WorkspaceID, "[Private]", "private", nil, nil)
	addDoc(f.WorkspaceID, "[Project]", "project", nil, uuid.NewString())
	other := f.Workspace(t, "Other docs", "other-docs-"+uuid.NewString())
	addDoc(other, "[Other workspace]", "workspace", nil, nil)

	empty, err := doclint.Scan(nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	job, err := DocsLintJob(pool, f.WorkspaceID, issue, empty.Digest(), `["Evidence"]`)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Kind: "issue", ID: issue}
	day := time.Date(2027, 1, 3, 1, 0, 0, 0, time.UTC)
	run := func(day time.Time) {
		t.Helper()
		var replicas sync.WaitGroup
		for replica := range 2 {
			replicas.Go(func() {
				manager := NewManager(pool, Options{RunnerID: fmt.Sprintf("replica-%d", replica)})
				manager.processPlan(ctx, job, scope, day, time.Now())
			})
		}
		replicas.Wait()
		if got := f.Count(t, `SELECT count(*) FROM sys_cron_executions
			 WHERE job_name=$1 AND scope_id=$2 AND plan_time=$3 AND status='SUCCESS' AND attempt=1`, job.Name, issue, day); got != 1 {
			t.Fatalf("expected exactly one completed claim for %v, got %d", day, got)
		}
	}
	check := func(want int, latest string) {
		t.Helper()
		if got := f.Count(t, "SELECT count(*) FROM comment WHERE issue_id=$1", issue); got != want {
			t.Fatalf("comment count = %d, want %d", got, want)
		}
		if got := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE issue_id=$1", issue); got != 0 {
			t.Fatalf("docs lint started %d agent runs", got)
		}
		if got := f.Count(t, "SELECT count(*) FROM issue_wakeup_receipt WHERE wakeup_id=$1", wakeup); got != 0 {
			t.Fatalf("docs lint emitted %d comment wakeup receipts", got)
		}

		if want == 0 {
			return
		}
		var body, author, kind string
		if err := pool.QueryRow(ctx, "SELECT content, author_type, type FROM comment WHERE issue_id=$1 ORDER BY created_at DESC, id DESC LIMIT 1", issue).Scan(&body, &author, &kind); err != nil {
			t.Fatal(err)
		}
		if author != "system" || kind != "system" || !strings.Contains(body, latest) || strings.Contains(body, "[") {
			t.Fatalf("unexpected report: %s %s %q", author, kind, body)
		}
	}

	run(day)
	check(0, "")
	doc := addDoc(f.WorkspaceID, "[Workspace finding]", "workspace", folder, nil)
	run(day.Add(24 * time.Hour))
	check(1, "BLOCK · title · 1")
	run(day.Add(24 * time.Hour))
	run(day.Add(48 * time.Hour))
	check(1, "BLOCK · title · 1")

	f.Exec(t, "UPDATE doc_folder SET parent_id=id WHERE id=$1", folder)
	run(day.Add(72 * time.Hour))
	check(2, "Không đọc đủ dữ liệu.")
	run(day.Add(96 * time.Hour))
	check(2, "Không đọc đủ dữ liệu.")

	f.Exec(t, "UPDATE doc_folder SET parent_id=NULL WHERE id=$1", folder)
	f.Exec(t, "UPDATE doc SET title='Valid workspace title' WHERE id=$1", doc)
	run(day.Add(120 * time.Hour))
	check(3, "BLOCK · title · 0")
	f.Comment(t, issue, "Ordinary comment")
	if got := f.Count(t, "SELECT count(*) FROM issue_wakeup_receipt WHERE wakeup_id=$1", wakeup); got != 1 {
		t.Fatalf("ordinary comment emitted %d receipts, want 1", got)
	}
}
