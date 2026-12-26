package handler

import (
	"testing"
)

// The deployment sweep classifies merges the merge itself could not (RC-342):
// those made while the gate was off, and those whose classification failed.

// unclassified links a merged pull request whose merge stored no class. The
// repository has no readable rules until the test adds them.
func (e evidenceTest) unclassified(issue string) (repo string) {
	e.t.Helper()
	repo, merge := e.mergedPR(issue, "")
	merge()
	return repo
}

func (e evidenceTest) storedClass(repo string) (class string) {
	e.t.Helper()
	dbfx.QueryRow(e.t, `SELECT COALESCE(delivery_class, '') FROM github_pull_request WHERE workspace_id = $1 AND repo_name = $2`, testWorkspaceID, repo).Scan(&class)
	return class
}

// hourPasses ages the last classification attempt past the retry bound.
func (e evidenceTest) hourPasses(repo string) {
	e.t.Helper()
	dbfx.Exec(e.t, `UPDATE github_pull_request SET delivery_class_attempted_at = delivery_class_attempted_at - interval '61 minutes' WHERE workspace_id = $1 AND repo_name = $2`, testWorkspaceID, repo)
}

func TestTransitionEvidenceSweepClassifiesAMergeMadeWithTheGateOff(t *testing.T) {
	e := newEvidenceTest(t)
	setTransitionGateForTest(t, map[string]any{"enabled": false})
	issue := e.issue()
	repo, merge := e.mergedPR(issue, "pipeline")
	merge()
	gateOn(t)
	e.refused(issue, "delivery_class_unknown")

	// One sweep classifies the merge and then checks it against the deployment.
	e.ancestry.contains[repo+"@sha-with"] = true
	e.record(repo, "sha-with")
	e.sweep()
	e.accepted(issue)
}

func TestTransitionEvidenceSweepRetriesAFailedClassificationHourly(t *testing.T) {
	e := newEvidenceTest(t)
	issue := e.issue()
	repo := e.unclassified(issue) // the merge is the first attempt
	for range 3 {
		e.sweep()
	}
	if e.ancestry.classified != 1 {
		t.Fatalf("classifications within the hour = %d, want only the merge's", e.ancestry.classified)
	}
	for range 2 { // still unreadable: one more call per hour
		e.hourPasses(repo)
		e.sweep()
		e.sweep()
	}
	if e.ancestry.classified != 3 {
		t.Fatalf("classifications after two hours = %d, want 3", e.ancestry.classified)
	}
	e.refused(issue, "delivery_class_unknown")

	e.ancestry.classes[repo] = "none"
	e.hourPasses(repo)
	e.sweep()
	e.accepted(issue)
}

func TestTransitionEvidenceSweepKeepsAStoredClass(t *testing.T) {
	e := newEvidenceTest(t)
	issue := e.issue()
	repo, merge := e.mergedPR(issue, "live")
	merge()
	e.ancestry.classes[repo] = "none"
	e.hourPasses(repo)
	e.sweep()
	merge() // a replayed merge does not relax it either
	if got := e.storedClass(repo); got != "live" {
		t.Fatalf("class = %q, want live", got)
	}
}

// A backlog of failing pull requests larger than one sweep's batch leaves the
// queue for an hour, so it cannot keep the others out.
func TestTransitionEvidenceSweepFailuresDoNotStarve(t *testing.T) {
	e := newEvidenceTest(t)
	setTransitionGateForTest(t, map[string]any{"enabled": false})
	issue := e.issue()
	good, _ := e.mergedPR(issue, "none")
	for range classifyBatchForTest {
		e.mergedPR(issue, "")
	}
	// The good one was tried longest after the never-tried failures.
	dbfx.Exec(t, `UPDATE github_pull_request SET delivery_class_attempted_at = now() - interval '2 hours' WHERE workspace_id = $1 AND repo_name = $2`, testWorkspaceID, good)
	gateOn(t)
	e.sweep()
	e.sweep()
	if got := e.storedClass(good); got != "none" {
		t.Fatalf("class = %q after two sweeps, want none", got)
	}
	if want := classifyBatchForTest + 1; e.ancestry.classified != want {
		t.Fatalf("classifications = %d, want %d", e.ancestry.classified, want)
	}
}

func TestTransitionEvidenceSweepSkips(t *testing.T) {
	skipped := func(t *testing.T, gate bool, status string) {
		t.Helper()
		e := newEvidenceTest(t)
		setTransitionGateForTest(t, map[string]any{"enabled": false})
		issue := e.issue()
		repo, merge := e.mergedPR(issue, "none")
		merge()
		dbfx.Exec(t, `UPDATE issue SET status = $2 WHERE id = $1`, issue, status)
		setTransitionGateForTest(t, map[string]any{"enabled": gate})
		e.sweep()
		var attempted bool
		dbfx.QueryRow(t, `SELECT delivery_class_attempted_at IS NOT NULL FROM github_pull_request WHERE repo_name = $1`, repo).Scan(&attempted)
		if e.ancestry.classified != 0 || e.storedClass(repo) != "" || attempted {
			t.Fatalf("classified %d times, class %q, attempt recorded %v", e.ancestry.classified, e.storedClass(repo), attempted)
		}
	}
	t.Run("gate off", func(t *testing.T) { skipped(t, false, "in_review") })
	t.Run("done issue", func(t *testing.T) { skipped(t, true, "done") })
	t.Run("cancelled issue", func(t *testing.T) { skipped(t, true, "cancelled") })
}

// classifyBatchForTest is one sweep's classification batch.
const classifyBatchForTest = 50
