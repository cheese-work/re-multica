package daemon

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

var taskCacheEnvKeys = []string{"XDG_CACHE_HOME", "GOCACHE", "GOMODCACHE", "npm_config_cache", "GRADLE_USER_HOME", "PIP_CACHE_DIR"}

// runCacheProbeTask runs a fake agent that records the cache env it was given
// and, when GOMODCACHE points somewhere, seeds a Go-modcache style read-only
// tree there (6 bytes of regular files).
func runCacheProbeTask(t *testing.T, isolation bool, customEnv map[string]string) (got map[string]string, envRoot, taskLogText string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell-script agent fixture is POSIX-only")
	}
	workspacesRoot := t.TempDir()
	workspaceID, taskID := "ws-task-cache", "task-cache-probe"
	envRoot = execenv.PredictRootDir(execenv.RootDirParams{WorkspacesRoot: workspacesRoot, WorkspaceID: workspaceID, TaskID: taskID})

	captureFile := filepath.Join(t.TempDir(), "agent-env.txt")
	fakeBin := filepath.Join(t.TempDir(), "claude")
	script := `#!/bin/sh
for k in ` + strings.Join(taskCacheEnvKeys, " ") + `; do
  eval "v=\${$k-<unset>}"
  printf '%s=%s\n' "$k" "$v" >> "$CAPTURE_FILE"
done
case "$GOMODCACHE" in
  "$MULTICA_TEST_ENV_ROOT"/*)
    mkdir -p "$GOMODCACHE/m@v1" && printf 'abcdef' > "$GOMODCACHE/m@v1/m.go"
    chmod 0444 "$GOMODCACHE/m@v1/m.go" && chmod 0555 "$GOMODCACHE/m@v1" ;;
esac
IFS= read -r _
printf '%s\n' '{"type":"system","session_id":"sess-cache"}'
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"session_id":"sess-cache","result":"done"}'
`
	writeTestExecutable(t, fakeBin, []byte(script))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)

	d := &Daemon{
		client:         NewClient(srv.URL),
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		workspaces:     make(map[string]*workspaceState),
		runtimeIndex:   map[string]Runtime{"rt-1": {ID: "rt-1", Provider: "claude"}},
		activeEnvRoots: make(map[string]int),
		cfg: Config{
			WorkspacesRoot:     workspacesRoot,
			AgentTimeout:       5 * time.Second,
			ServerBaseURL:      srv.URL,
			TaskCacheIsolation: isolation,
			Agents:             map[string]AgentEntry{"claude": {Path: fakeBin}},
		},
	}
	env := map[string]string{"CAPTURE_FILE": captureFile, "MULTICA_TEST_ENV_ROOT": envRoot}
	for k, v := range customEnv {
		env[k] = v
	}
	task := Task{
		ID: taskID, WorkspaceID: workspaceID, RuntimeID: "rt-1", IssueID: "issue-cache",
		AgentID: "agent-cache", AuthToken: "mat_cache",
		Agent: &AgentData{ID: "agent-cache", Name: "test-agent", CustomEnv: env},
	}

	var logBuf bytes.Buffer
	taskLog := slog.New(slog.NewTextHandler(&logBuf, nil))
	result, err := d.runTask(context.Background(), task, "claude", 0, taskLog)
	if err != nil {
		t.Fatalf("runTask(): %v", err)
	}
	if result.Status != "completed" {
		t.Fatalf("runTask status = %q, want completed (comment=%q)", result.Status, result.Comment)
	}
	raw, err := os.ReadFile(captureFile)
	if err != nil {
		t.Fatalf("read captured agent env: %v", err)
	}
	got = make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		k, v, _ := strings.Cut(line, "=")
		got[k] = v
	}
	return got, envRoot, logBuf.String()
}

func TestRunTaskCacheIsolationPointsCachesAtTaskDirAndPurgesIt(t *testing.T) {
	got, envRoot, logText := runCacheProbeTask(t, true, map[string]string{"PIP_CACHE_DIR": "/custom/pip"})

	cacheDir := filepath.Join(envRoot, execenv.TaskCacheDirName)
	for _, key := range taskCacheEnvKeys {
		if key == "PIP_CACHE_DIR" {
			continue
		}
		if v := got[key]; v != cacheDir && !strings.HasPrefix(v, cacheDir+string(filepath.Separator)) {
			t.Fatalf("%s = %q, want a path under the task cache dir %q", key, v, cacheDir)
		}
	}
	if got["PIP_CACHE_DIR"] != "/custom/pip" {
		t.Fatalf("PIP_CACHE_DIR = %q, want the custom_env value to win", got["PIP_CACHE_DIR"])
	}
	if _, err := os.Lstat(cacheDir); !os.IsNotExist(err) {
		t.Fatalf("task cache dir still present after run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(envRoot, "workdir")); err != nil {
		t.Fatalf("env root workdir must survive the purge: %v", err)
	}
	if !strings.Contains(logText, `msg="task cache dir purged"`) || !strings.Contains(logText, "bytes_reclaimed=6") {
		t.Fatalf("missing bytes-reclaimed log line; task log:\n%s", logText)
	}
}

func TestRunTaskCacheIsolationOffLeavesEnvAndDiskUnchanged(t *testing.T) {
	inherited := make(map[string]string)
	for _, key := range taskCacheEnvKeys {
		if v, ok := os.LookupEnv(key); ok {
			inherited[key] = v
		} else {
			inherited[key] = "<unset>"
		}
	}
	got, envRoot, logText := runCacheProbeTask(t, false, nil)

	for _, key := range taskCacheEnvKeys {
		if got[key] != inherited[key] {
			t.Fatalf("%s = %q with isolation off, want inherited %q", key, got[key], inherited[key])
		}
	}
	if _, err := os.Lstat(filepath.Join(envRoot, execenv.TaskCacheDirName)); !os.IsNotExist(err) {
		t.Fatalf("task cache dir created with isolation off: %v", err)
	}
	if strings.Contains(logText, "task cache dir") {
		t.Fatalf("unexpected task cache log with isolation off:\n%s", logText)
	}
}

func TestLoadConfigTaskCacheIsolationDefaultsOff(t *testing.T) {
	stageFakeAgent(t)
	redirectTestHome(t, t.TempDir())
	t.Setenv("SHELL", filepath.Join(t.TempDir(), "missing-shell"))
	base := Overrides{ServerURL: "http://localhost:0", WorkspacesRoot: t.TempDir()}

	t.Setenv("MULTICA_TASK_CACHE_ISOLATION", "")
	cfg, err := LoadConfig(base)
	if err != nil {
		t.Fatalf("LoadConfig default: %v", err)
	}
	if cfg.TaskCacheIsolation {
		t.Fatal("task cache isolation must default off")
	}
	t.Setenv("MULTICA_TASK_CACHE_ISOLATION", "true")
	if cfg, err = LoadConfig(base); err != nil || !cfg.TaskCacheIsolation {
		t.Fatalf("MULTICA_TASK_CACHE_ISOLATION=true: enabled=%v err=%v, want enabled", cfg.TaskCacheIsolation, err)
	}
}
