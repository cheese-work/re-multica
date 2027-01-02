package testutil

import (
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

// ExerciseRecoveryStops applies the same history to every flow recovery path.
// The optional bulk endpoint replaces the direct fixture write in that case.
func (f *Fixture) ExerciseRecoveryStops(t *testing.T, issue, target, runtime string, bulk func(*testing.T, string), check func(*testing.T, bool)) {
	t.Helper()
	other := f.Agent(t, "other agent", runtime)
	for _, scenario := range []struct {
		name, stop, later string
		allow             bool
	}{
		{name: "no Stop", allow: true},
		{name: "member Stop", stop: "human"},
		{name: "bulk member Stop", stop: "bulk"},
		{name: "another agent completes", stop: "human", later: "other"},
		{name: "same agent automatic run", stop: "human", later: "automatic"},
		{name: "same agent automatic retry of member run", stop: "human", later: "retry"},
		{name: "member restarts the same agent", stop: "human", later: "human", allow: true},
		{name: "member reruns the same agent", stop: "human", later: "rerun", allow: true},
		{name: "member mentions the same agent", stop: "human", later: "comment", allow: true},
		{name: "delayed mention predates Stop", stop: "human", later: "old comment"},
		{name: "member starts another agent", stop: "human", later: "other human"},
		{name: "system cancellation", stop: "system", allow: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			now := time.Now().UTC()
			var stopped string
			if scenario.stop != "" {
				stopped = f.Task(t, target, Cols{"issue_id": issue, "runtime_id": runtime,
					"status": "running", "created_at": now.Add(-time.Minute), "started_at": now.Add(-time.Minute)})
				if scenario.stop == "bulk" && bulk != nil {
					bulk(t, stopped)
				} else {
					actor := scenario.stop
					if actor == "bulk" || actor == "human" {
						actor = string(publicapiv1.ActorMember)
					}
					f.Exec(t, "UPDATE agent_task_queue SET status='cancelled',completed_at=$2,cancelled_by_type=$3 WHERE id=$1", stopped, now, actor)
				}
			}
			if scenario.later != "" {
				agent := target
				if scenario.later == "other" || scenario.later == "other human" {
					agent = other
				}
				start := now.Add(time.Second)
				cols := Cols{"issue_id": issue, "runtime_id": runtime, "status": "completed", "created_at": start,
					"started_at": start, "completed_at": start, "originator_source": "direct_human", "trigger_evidence_kind": "issue_assignment"}
				switch scenario.later {
				case "human", "other human":
					cols["context"] = `{"member_started":true}`
				case "rerun":
					cols["trigger_evidence_kind"] = "rerun"
				case "comment", "old comment":
					commentAt := start
					if scenario.later == "old comment" {
						commentAt = now.Add(-time.Second)
					}
					cols["context"] = `{"member_started":true}`
					cols["trigger_evidence_kind"] = "comment"
					cols["trigger_evidence_ref_id"] = f.Comment(t, issue, "Please rerun", Cols{"created_at": commentAt})
				case "retry":
					cols["context"] = `{"member_started":true}`
					cols["retry_of_task_id"] = stopped
				}
				f.Task(t, agent, cols)
			}
			check(t, scenario.allow)
		})
	}
}
