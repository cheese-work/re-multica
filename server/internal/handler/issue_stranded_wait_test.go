package handler

import (
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

type strandedWaitList struct {
	Issues []struct {
		ID         string   `json:"id"`
		Identifier string   `json:"identifier"`
		Status     string   `json:"status"`
		IdleSince  string   `json:"idle_since"`
		Reasons    []string `json:"reasons"`
	} `json:"issues"`
}

func listStrandedWaits(t *testing.T, query string) strandedWaitList {
	t.Helper()
	var out strandedWaitList
	testutil.Call(t, testHandler.ListStrandedWaitIssues, newRequest("GET", "/api/issues/stranded"+query, nil)).Want(http.StatusOK).JSON(&out)
	return out
}

// RC-312: GET /api/issues/stranded lists the issues parked in a wait status
// that nothing will wake: no open typed blocker, no wakeup that can still
// fire, no pending run, and no activity for the idle window. It only reads.
func TestListStrandedWaitIssues(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	agent := dbfx.Agent(t, "stranded wait agent", testRuntimeID)
	issue := func(name, status string) string {
		return dbfx.Issue(t, "stranded wait "+name, testutil.Cols{"status": status})
	}
	wakeup := func(issueID string, enabled bool, rule any) {
		dbfx.Insert(t, "issue_wakeup", testutil.Cols{
			"id": testutil.Raw("gen_random_uuid()"), "workspace_id": testWorkspaceID, "issue_id": issueID, "agent_id": agent, "created_by": testUserID,
			"instruction": "check", "kind": "event", "mode": "continuous",
			"event_types": []string{"comment.created"}, "enabled": enabled, "system_rule": rule,
		})
	}
	blockedBy := func(issueID, blockerID string) {
		dbfx.InsertNoID(t, "issue_blocker", testutil.Cols{
			"workspace_id": testWorkspaceID, "issue_id": issueID, "blocker_issue_id": blockerID,
			"created_by_type": "member", "created_by_id": testUserID,
		}, "issue_id = $1", issueID)
	}
	task := func(issueID, status string) {
		dbfx.Task(t, agent, testutil.Cols{"issue_id": issueID, "runtime_id": testRuntimeID, "status": status})
	}

	// want maps each idle fixture to whether the report must list it.
	want := map[string]bool{}
	idle := func(name, status string, reported bool) string {
		id := issue(name, status)
		want[id] = reported
		return id
	}
	idle("blocked", "blocked", true)
	idle("pilot accept", "pilot_accept", true)
	idle("merged", "merged", true)
	idle("in progress", "in_progress", false)

	openBlocker := idle("open blocker", "blocked", false)
	blockedBy(openBlocker, issue("open prerequisite", "todo"))
	doneBlocker := idle("done blocker", "blocked", true)
	blockedBy(doneBlocker, issue("done prerequisite", "done"))

	wakeup(idle("live wakeup", "blocked", false), true, nil)
	wakeup(idle("disabled wakeup", "blocked", true), false, nil)
	wakeup(idle("spent blockers rule", "blocked", true), true, "blockers_done")
	armedRule := idle("armed blockers rule", "blocked", false)
	wakeup(armedRule, true, "blockers_done")
	parent := idle("open child", "blocked", false)
	wakeup(parent, true, "child_done")
	dbfx.Issue(t, "stranded wait child", testutil.Cols{"status": "todo", "parent_issue_id": parent})

	task(idle("queued run", "merged", false), "queued")
	task(idle("finished run", "merged", true), "completed")

	recent := issue("recent", "blocked")
	want[recent] = false

	ids := make([]string, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	// Age every fixture after its edges exist, so no insert can refresh it.
	dbfx.Exec(t, `UPDATE issue SET updated_at = now() - interval '7 hours', last_activity_at = now() - interval '7 hours'
		WHERE id = ANY($1::uuid[]) AND id <> $2`, ids, recent)
	dbfx.Exec(t, `UPDATE issue SET updated_at = now() - interval '1 hour', last_activity_at = now() - interval '1 hour' WHERE id = $1`, recent)
	// A delivered or parked system rule has no next fire time; a blocker
	// change arms it again. Only the armed control keeps one.
	dbfx.Exec(t, `UPDATE issue_wakeup SET next_fire_at = NULL WHERE issue_id = ANY($1::uuid[]) AND system_rule IS NOT NULL`, ids)
	dbfx.Exec(t, `UPDATE issue_wakeup SET next_fire_at = now() WHERE issue_id = $1`, armedRule)

	snapshot := func() string {
		var s string
		dbfx.QueryRow(t, `SELECT (SELECT count(*) FROM agent_task_queue WHERE issue_id = ANY($1::uuid[]))::text || '/' ||
			(SELECT string_agg(updated_at::text || status, ',' ORDER BY id) FROM issue WHERE id = ANY($1::uuid[]))`, ids).Scan(&s)
		return s
	}
	before := snapshot()

	reported := func(list strandedWaitList) []string {
		var got []string
		for _, row := range list.Issues {
			if _, mine := want[row.ID]; mine {
				got = append(got, row.ID)
				if !strings.Contains(row.Identifier, "-") || row.IdleSince == "" {
					t.Fatalf("row %s lacks identifier or idle_since: %+v", row.ID, row)
				}
			}
		}
		sort.Strings(got)
		return got
	}
	var expected []string
	for id, ok := range want {
		if ok {
			expected = append(expected, id)
		}
	}
	sort.Strings(expected)

	if got := reported(listStrandedWaits(t, "")); strings.Join(got, ",") != strings.Join(expected, ",") {
		t.Fatalf("default report listed\n%v\nwant\n%v", got, expected)
	}
	if got := reported(listStrandedWaits(t, "?status=pilot_accept")); len(got) != 1 {
		t.Fatalf("status filter listed %d fixtures, want only pilot_accept", len(got))
	}
	if got := reported(listStrandedWaits(t, "?idle=8h")); len(got) != 0 {
		t.Fatalf("an 8h window listed %d issues idle for 7h", len(got))
	}
	if got := reported(listStrandedWaits(t, "?idle=30m")); len(got) != len(expected)+1 {
		t.Fatalf("a 30m window listed %d fixtures, want %d plus the recent one", len(got), len(expected))
	}
	testutil.Call(t, testHandler.ListStrandedWaitIssues, newRequest("GET", "/api/issues/stranded?idle=soon", nil)).Want(http.StatusBadRequest)

	if after := snapshot(); after != before {
		t.Fatalf("the report wrote: before %s, after %s", before, after)
	}
}

// RC-312: the report has no row cap, so a large backlog is never cut off.
func TestListStrandedWaitIssuesReturnsEveryRow(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	const n = 201
	mine := map[string]bool{}
	for i := 0; i < n; i++ {
		mine[dbfx.Issue(t, "stranded wait backlog", testutil.Cols{"status": "stranded_backlog"})] = true
	}
	ids := make([]string, 0, n)
	for id := range mine {
		ids = append(ids, id)
	}
	dbfx.Exec(t, `UPDATE issue SET updated_at = now() - interval '7 hours', last_activity_at = now() - interval '7 hours' WHERE id = ANY($1::uuid[])`, ids)

	got := 0
	for _, row := range listStrandedWaits(t, "?status=stranded_backlog").Issues {
		if mine[row.ID] {
			got++
		}
	}
	if got != n {
		t.Fatalf("report listed %d of %d stranded issues", got, n)
	}
}

func TestListStrandedWaitIssuesIneffectiveWakeups(t *testing.T) {
	agent := dbfx.Agent(t, "stranded condition agent", testRuntimeID)
	for _, tc := range []struct {
		name, targetStatus, reason string
		alsoWaiting                bool
	}{
		{name: "condition already met", targetStatus: "done", reason: "Wakeup condition already met"},
		{name: "target in backlog", targetStatus: "backlog", reason: "Wakeup target is in backlog"},
		{name: "target cancelled", targetStatus: "cancelled", reason: "Wakeup target is cancelled"},
		{name: "conflicts only", reason: "Wakeup only watches for merge conflicts"},
		{name: "healthy dependency", targetStatus: "in_progress"},
		{name: "conflicts with healthy dependency", targetStatus: "in_progress", alsoWaiting: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := dbfx.Issue(t, tc.name, testutil.Cols{"status": "blocked"})
			insert := func(condition map[string]string) {
				payload, err := json.Marshal(condition)
				if err != nil {
					t.Fatal(err)
				}
				dbfx.Insert(t, "issue_wakeup", testutil.Cols{
					"id": testutil.Raw("gen_random_uuid()"), "workspace_id": testWorkspaceID, "issue_id": id,
					"agent_id": agent, "created_by": testUserID, "instruction": "continue", "kind": "event",
					"mode": "once", "event_types": []string{"condition.met"}, "condition": payload, "enabled": true,
				})
			}
			if tc.targetStatus == "" || tc.alsoWaiting {
				insert(map[string]string{"type": "pull_request", "event": "conflicts"})
			}
			if tc.targetStatus != "" {
				target := dbfx.Issue(t, "target", testutil.Cols{"status": tc.targetStatus})
				insert(map[string]string{"type": "other_issue", "issue_id": target, "state": "done"})
			}
			dbfx.Exec(t, `UPDATE issue SET updated_at = now() - interval '7 hours',
				last_activity_at = now() - interval '7 hours' WHERE id = $1`, id)

			for _, row := range listStrandedWaits(t, "").Issues {
				if row.ID != id {
					continue
				}
				if tc.reason == "" || !slices.Contains(row.Reasons, tc.reason) {
					t.Fatalf("reported with reasons %v, want %q", row.Reasons, tc.reason)
				}
				return
			}
			if tc.reason != "" {
				t.Fatalf("issue missing from stranded report, want %q", tc.reason)
			}
		})
	}
}
