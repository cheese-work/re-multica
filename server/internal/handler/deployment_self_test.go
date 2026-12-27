package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestServerDeploymentObservation(t *testing.T) {
	ctx := context.Background()
	dbfx.Cleanup(t, `DELETE FROM github_deployment_state WHERE workspace_id=$1 AND repo_owner='cheese-work' AND repo_name='re-multica'`, testWorkspaceID)
	dbfx.Exec(t, `INSERT INTO github_installation (id, workspace_id, installation_id, account_login, account_type) VALUES (gen_random_uuid(), $1, 794794, 'cheese-work', 'Organization') ON CONFLICT DO NOTHING`, testWorkspaceID)
	dbfx.Cleanup(t, `DELETE FROM github_installation WHERE workspace_id=$1 AND installation_id=794794`, testWorkspaceID)
	oldSHA, oldAt := testHandler.ServerCommit, testHandler.ServerStartedAt
	t.Cleanup(func() { testHandler.ServerCommit, testHandler.ServerStartedAt = oldSHA, oldAt })
	count := func() int {
		var n int
		dbfx.QueryRow(t, `SELECT count(*) FROM github_deployment_state WHERE workspace_id=$1 AND repo_owner='cheese-work' AND repo_name='re-multica'`, testWorkspaceID).Scan(&n)
		return n
	}
	for _, unknown := range []string{"", "dev", "0123456", string(make([]byte, 40))} {
		testHandler.ServerCommit = unknown
		testHandler.ServerStartedAt = time.Now().Add(-time.Hour)
		if err := testHandler.recordServerDeployment(ctx); err != nil {
			t.Fatal(err)
		}
		if count() != 0 {
			t.Fatal("unknown commit stored")
		}
	}
	// A process that is still in the deploy verification window must not
	// release delivery waits, even though its build commit is known.
	for _, start := range []time.Time{time.Time{}, time.Now().Add(time.Minute), time.Now(), time.Now().Add(-19 * time.Minute)} {
		testHandler.ServerCommit, testHandler.ServerStartedAt = deploySHANew, start
		if err := testHandler.recordServerDeployment(ctx); err != nil {
			t.Fatal(err)
		}
		if count() != 0 {
			t.Fatal("server reported live before the grace period")
		}
	}
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	testHandler.ServerCommit, testHandler.ServerStartedAt = deploySHANew, at
	if err := testHandler.recordServerDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	var recordedAt time.Time
	var firstWrite, retryWrite string
	dbfx.QueryRow(t, `SELECT deployed_at, xmin::text FROM github_deployment_state WHERE workspace_id=$1 AND repo_owner='cheese-work' AND repo_name='re-multica'`, testWorkspaceID).Scan(&recordedAt, &firstWrite)
	if !recordedAt.Equal(at) {
		t.Fatal("self report did not retain process start time")
	}
	if err := testHandler.recordServerDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	dbfx.QueryRow(t, `SELECT xmin::text FROM github_deployment_state WHERE workspace_id=$1 AND repo_owner='cheese-work' AND repo_name='re-multica'`, testWorkspaceID).Scan(&retryWrite)
	if retryWrite != firstWrite {
		t.Fatal("repeated sweep rewrote the deployment")
	}
	if count() != 1 {
		t.Fatal("self report not stored once")
	}
	if err := testHandler.saveDeployment(ctx, parseUUID(testWorkspaceID), "cheese-work", "re-multica", "live", deploySHANew, at, 794); err != nil {
		t.Fatal(err)
	}
	if count() != 1 {
		t.Fatal("webhook duplicated self report")
	}
	if err := testHandler.saveDeployment(ctx, parseUUID(testWorkspaceID), "cheese-work", "re-multica", "live", deploySHAOld, at.Add(-time.Second), 795); err != nil {
		t.Fatal(err)
	}
	var sha string
	read := func() string {
		dbfx.QueryRow(t, `SELECT sha FROM github_deployment_state WHERE workspace_id=$1 AND repo_owner='cheese-work' AND repo_name='re-multica'`, testWorkspaceID).Scan(&sha)
		return sha
	}
	if read() != deploySHANew {
		t.Fatal("older fact overwrote latest")
	}
	// A delayed self-report must not overwrite a newer successful webhook.
	testHandler.ServerStartedAt = at.Add(-time.Second)
	if err := testHandler.recordServerDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	var statusID int64
	dbfx.QueryRow(t, `SELECT status_id FROM github_deployment_state WHERE workspace_id=$1 AND repo_owner='cheese-work' AND repo_name='re-multica'`, testWorkspaceID).Scan(&statusID)
	if statusID != 794 {
		t.Fatal("older self report replaced newer webhook")
	}
	// A rollback process also waits for the grace period.
	testHandler.ServerCommit, testHandler.ServerStartedAt = deploySHAOld, time.Now()
	if err := testHandler.recordServerDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	if read() != deploySHANew {
		t.Fatal("rollback reported before the grace period")
	}
	testHandler.ServerStartedAt = at.Add(time.Second)
	if err := testHandler.recordServerDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	if read() != deploySHAOld {
		t.Fatal("rollback not shown")
	}
}

func TestDeploymentReadWorkspaceAndSource(t *testing.T) {
	body, _ := recordDeploymentForTest(t, "read-"+workflowTestSuffix())
	testutil.Call(t, testHandler.RecordDeployment, newRequest("POST", "/api/deployments/record", body)).Want(http.StatusOK)
	resp := testutil.Call(t, testHandler.ListDeployments, newRequest("GET", "/api/deployments", nil)).Want(http.StatusOK)
	var rows []struct {
		Owner  string `json:"repo_owner"`
		Repo   string `json:"repo_name"`
		Source string `json:"source"`
		SHA    string `json:"sha"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.Owner+"/"+r.Repo == body["repository"] {
			found = true
			if r.Source != "manual" || r.SHA != deploySHAOld {
				t.Fatalf("unexpected read: %+v", r)
			}
		}
	}
	if !found {
		t.Fatal("missing manual record")
	}
}

func TestDeploymentReadWarnsMissingLive(t *testing.T) {
	seedTestCatalog(t)
	agent := seededReadyAgentID(t)
	repo := "missing-" + workflowTestSuffix()
	issue := deployTestIssue(t, "missing live")
	mergedPRForDeployTest(t, issue, 1, repo, 9)
	deployedWaitForTest(t, issue, agent)
	resp := testutil.Call(t, testHandler.ListDeployments, newRequest("GET", "/api/deployments", nil)).Want(http.StatusOK)
	var rows []struct {
		Repo   string  `json:"repo_name"`
		Source string  `json:"source"`
		SHA    *string `json:"sha"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Repo == repo {
			if r.Source != "unknown" || r.SHA != nil {
				t.Fatal(r)
			}
			return
		}
	}
	t.Fatal("missing-deployment warning absent")
}
