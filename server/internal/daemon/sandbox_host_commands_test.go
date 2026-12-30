package daemon

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/localenv"
)

func TestSandboxHostRejectsEnvironmentStart(t *testing.T) {
	root := t.TempDir()
	launcher := filepath.Join(root, "bin", "codex")
	if err := os.MkdirAll(filepath.Dir(launcher), 0700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		launcher:                           "exec \"$(dirname \"$0\")/../rc-run\" codex \"$@\"\n",
		filepath.Join(root, "rc-run"):      "#!/bin/false\n",
		filepath.Join(root, "rc-run.toml"): "sandbox = \"on\"\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}

	cfg := Config{WorkspacesRoot: root, Agents: map[string]AgentEntry{"codex": {Path: launcher}}}
	s := newEnvironmentService(cfg, nil, nil, slog.Default())
	d := &Daemon{cfg: cfg, environments: s, logger: slog.Default()}
	workDir := filepath.Join(root, "workdir", "repo")
	configDir := filepath.Join(workDir, ".multica")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "environments.toml"), []byte("[environments.demo]\nstart = \"exit 0\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stopTracking := s.trackTask(root, localenv.Task{TaskID: "task", IssueID: "issue", WorkspaceID: "ws"})
	defer stopTracking()
	d.registerActiveRepoCheckoutTask("fixture-task", activeRepoCheckoutTask{TaskID: "task", IssueID: "issue", WorkspaceID: "ws", WorkDir: workDir})
	body, err := json.Marshal(environmentStartRequest{Name: "demo", Dir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	mux := d.healthMux(time.Now(), "")
	rec := doEnvironmentRequest(mux.ServeHTTP, "/environments/start", "fixture-task", string(body))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "sandbox") {
		t.Errorf("CLI start: HTTP %d %s", rec.Code, rec.Body.String())
	}
	result := s.carryOut(t.Context(), EnvironmentCommand{Action: "start", TaskID: "task", IssueID: "issue", WorkspaceID: "ws", Repo: "repo", Name: "demo"})
	if result.OK || !strings.Contains(result.Error, "sandbox") {
		t.Errorf("issue start: %+v", result)
	}
	rec = doEnvironmentRequest(mux.ServeHTTP, "/apps/cli/activate", "fixture-task", `{"app":"feishu"}`)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "sandbox") {
		t.Errorf("app activation: HTTP %d %s", rec.Code, rec.Body.String())
	}
	if got := s.manager.Snapshot(); len(got) != 0 {
		t.Errorf("started an environment: %+v", got)
	}
}
