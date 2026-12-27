package handler

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestPackageRunToken(t *testing.T) {
	fake := newFakeRepositoryGitHub(t, "tevo-studio")
	fake.repositoryName = "AlLoWeD"
	t.Setenv("GITHUB_PACKAGE_RUN_SECRET", "synthetic-broker-secret")
	linkGitHubInstallation(t, testWorkspaceID, "tevo-studio")
	setHandlerTestWorkspaceRepos(t, []map[string]string{{"url": "https://github.com/tevo-studio/allowed"}, {"url": "https://github.com/tevo-studio/other"}})
	project := dbfx.Project(t, "package project")
	dbfx.Exec(t, `INSERT INTO project_resource (project_id,workspace_id,resource_type,resource_ref,position) VALUES ($1,$2,'github_repo','{"url":"https://github.com/tevo-studio/allowed"}'::jsonb,0)`, project, testWorkspaceID)
	rt := dbfx.Runtime(t, "package runtime")
	agent := dbfx.Agent(t, "package agent", rt)
	issue := dbfx.Issue(t, "package issue", testutil.Cols{"project_id": project})
	task := dbfx.Task(t, agent, testutil.Cols{"runtime_id": rt, "issue_id": issue, "status": "running", "started_at": testutil.Raw("now()")})
	var logs bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(logger) })
	call := func(body string, status int) string {
		var input any
		if err := json.Unmarshal([]byte(body), &input); err != nil {
			t.Fatal(err)
		}
		req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/workspaces/"+testWorkspaceID+"/github/repo-token", input)
		req = withURLParam(req, "workspaceId", testWorkspaceID)
		w := testutil.Call(t, testHandler.IssueDaemonGitHubRepoToken, req).Want(status)
		return w.Body.String()
	}
	body := `{"purpose":"package-run","task_id":"` + task + `","repo_url":"https://github.com/tevo-studio/allowed"}`
	var response map[string]any
	if err := json.Unmarshal([]byte(call(body, 200)), &response); err != nil {
		t.Fatal(err)
	}
	if response["attestation"] == "" || response["attestation"] == nil {
		t.Fatal("missing attestation")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(response["attestation"].(string), ".")[0])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["repo"] != "tevo-studio/AlLoWeD" {
		t.Fatalf("attested repository %v, want GitHub canonical tevo-studio/AlLoWeD", claims["repo"])
	}
	for _, status := range []string{"completed", "cancelled"} {
		dbfx.Exec(t, "UPDATE agent_task_queue SET status=$1 WHERE id=$2", status, task)
		call(body, 403)
	}
	dbfx.Exec(t, "UPDATE agent_task_queue SET status='running' WHERE id=$1", task)
	call(strings.Replace(body, "/allowed", "/other", 1), 403)
	call(strings.TrimSuffix(body, "}")+`,"permissions":{"contents":"write"}}`, 400)
	call(strings.TrimSuffix(body, "}")+`,"repo_urls":["https://github.com/tevo-studio/other"]}`, 400)
	fake.permissions = map[string]string{"metadata": "read", "contents": "read"}
	call(body, 502)
	if fake.revoked != 1 {
		t.Fatal("wider token not revoked")
	}
	t.Setenv("GITHUB_PACKAGE_RUN_SECRET", "")
	call(body, 503)
	if strings.Contains(logs.String(), fakeRepositoryToken) {
		t.Fatal("credential appeared in audit logs")
	}
	var issued, refused bool
	decoder := json.NewDecoder(&logs)
	for decoder.More() {
		var record struct {
			Purpose, Result string
			UserID          string `json:"user_id"`
			TaskID          string `json:"task_id"`
			RuntimeID       string `json:"runtime_id"`
			Repositories    []string
			Permissions     map[string]string
		}
		if err := decoder.Decode(&record); err != nil {
			t.Fatal(err)
		}
		if record.Purpose != "package-run" || record.UserID != testUserID || record.TaskID != task ||
			record.RuntimeID != rt || len(record.Repositories) != 1 {
			continue
		}
		issued = issued || (record.Result == "issued" && record.Repositories[0] == "tevo-studio/allowed" &&
			len(record.Permissions) == 1 && record.Permissions["metadata"] == "read")
		refused = refused || (record.Result == "refused" && record.Repositories[0] == "tevo-studio/other")
	}
	if !issued || !refused {
		t.Fatalf("missing complete package-run audit record: issued=%v, refused=%v", issued, refused)
	}
}

// Optional contract replay against the gate's own worker and test suite.
func TestPackageRunGateContract(t *testing.T) {
	source := os.Getenv("PACKAGE_GATE_SOURCE")
	if source == "" {
		t.Skip("set PACKAGE_GATE_SOURCE to the package-gate checkout")
	}
	now := time.Now()
	grant := repositoriesInstallationToken{Token: "synthetic", OwnerID: 99, Repository: "tevo-studio/DeMo", ExpiresAt: now.Add(time.Hour)}
	proof := signPackageRun("local-only-broker-secret", "7", grant, now)
	input, _ := json.Marshal(map[string]any{"proof": proof, "now": now.UnixMilli()})
	script := `
 import {gate} from './package-gate/worker.ts';
 import assert from 'node:assert/strict';
 let data=''; for await (const x of process.stdin) data+=x;
 const {proof,now}=JSON.parse(data);
 const env={KEY_SECRET:'local-only-key-secret',RUN_SECRET:'local-only-broker-secret',MULTICA_APP_ID:'7',ORG_ID:'99',TENANT:'42'};
 const http=async()=>Response.json({total_count:1,repositories:[{full_name:'tevo-studio/DeMo',owner:{id:99}}]});
 const run=async(t,token='synthetic')=>gate(new Request('https://gate/exchange',{method:'POST',body:JSON.stringify({kind:'run',token,attestation:proof})}),env,{now:()=>t,http});
 assert.equal((await run(now)).status,200);
 assert.equal((await run(now+60001)).status,403);
 assert.equal((await run(now,'other-token')).status,403);
 console.log('Go attestation: gate accepted; expiry and digest refused');
 `
	cmd := exec.Command("node", "--input-type=module", "-e", script)
	cmd.Dir = source
	cmd.Stdin = bytes.NewReader(input)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gate contract: %v: %s", err, output)
	} else {
		t.Log(string(output))
	}
	cmd = exec.Command("node", "--test", filepath.Join("package-gate", "gate.test.ts"))
	cmd.Dir = source
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gate suite: %v: %s", err, output)
	} else {
		t.Log(string(output))
	}
}
