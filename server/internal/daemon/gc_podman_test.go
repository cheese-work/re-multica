//go:build linux

package daemon

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestPodmanGCOnlyReclaimsFinishedTestDatabases(t *testing.T) {
	const finished = "00000000-0000-0000-0000-000000000001"
	const active = "00000000-0000-0000-0000-000000000002"
	const unknown = "00000000-0000-0000-0000-000000000003"
	id := strings.Repeat("a", 64)
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("PODMAN_GC_TEST_TRACE", filepath.Join(dir, "trace"))
	t.Setenv("PODMAN_GC_TEST_ID", id)
	t.Setenv("PODMAN_GC_TEST_FINISHED", finished)
	t.Setenv("PODMAN_GC_TEST_ACTIVE", active)
	t.Setenv("PODMAN_GC_TEST_UNKNOWN", unknown)
	script := `#!/bin/sh
set -eu
test "$1" = --remote=false
shift
printf '%s\n' "$*" >> "$PODMAN_GC_TEST_TRACE"
case "$1:$2" in
  ps:--all)
    cat <<JSON
[
  {"Id":"$PODMAN_GC_TEST_ID","Labels":{"io.multica.test-db":"true","io.multica.run-id":"$PODMAN_GC_TEST_FINISHED"}},
  {"Id":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","Labels":{"io.multica.test-db":"true","io.multica.run-id":"$PODMAN_GC_TEST_ACTIVE"}},
  {"Id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","Labels":{"io.multica.test-db":"true","io.multica.run-id":"$PODMAN_GC_TEST_UNKNOWN"}},
  {"Id":"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd","Labels":{"io.multica.run-id":"$PODMAN_GC_TEST_FINISHED"}},
  {"Id":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","Labels":{"io.multica.test-db":"true","io.multica.run-id":"$PODMAN_GC_TEST_FINISHED"}}
]
JSON
    ;;
  container:inspect)
    if [ "$3" = "$PODMAN_GC_TEST_ID" ]; then
      echo '[{"HostConfig":{"AutoRemove":true},"Mounts":[{"Type":"tmpfs"}]}]'
    else
      echo '[{"HostConfig":{"AutoRemove":true},"Mounts":[{"Type":"volume"}]}]'
    fi
    ;;
  version:--format) echo "$PODMAN_GC_TEST_VERSION" ;;
  volume:ls)
    cat <<JSON
[
  {"Labels":{"io.multica.test-db":"true","io.multica.run-id":"$PODMAN_GC_TEST_FINISHED"}},
  {"Labels":{"io.multica.test-db":"true","io.multica.run-id":"$PODMAN_GC_TEST_ACTIVE"}},
  {"Labels":{}}
]
JSON
    ;;
  volume:prune) read -r answer; test "$answer" = y ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/daemon/tasks/" + finished + "/gc-check":
			_, _ = w.Write([]byte(`{"status":"cancelled"}`))
		case "/api/daemon/tasks/" + active + "/gc-check":
			_, _ = w.Write([]byte(`{"status":"running"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	d := &Daemon{client: NewClient(srv.URL), logger: slog.Default()}

	for _, version := range []string{"4.9.3", "6.0.0"} {
		t.Run(version, func(t *testing.T) {
			t.Setenv("PODMAN_GC_TEST_VERSION", version)
			trace := filepath.Join(dir, version)
			t.Setenv("PODMAN_GC_TEST_TRACE", trace)
			d.cleanFinishedPodmanTestDBs(t.Context())
			got, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			var mutations []string
			for _, cmd := range strings.Split(string(got), "\n") {
				if strings.HasPrefix(cmd, "container stop") || strings.HasPrefix(cmd, "container rm") || strings.HasPrefix(cmd, "volume prune") {
					mutations = append(mutations, cmd)
				}
			}
			want := "container stop --ignore " + id + "\ncontainer rm --ignore " + id
			if version == "6.0.0" {
				want += "\nvolume prune --filter label=io.multica.test-db=true --filter label=io.multica.run-id=" + finished
			}
			if strings.Join(mutations, "\n") != want {
				t.Fatalf("mutations = %q, want %q", mutations, want)
			}
		})
	}
}

// Run against a disposable Podman store with pgvector:pg17 already loaded.
func TestPodmanGCPrivateStorePreservesUnlabelledVolume(t *testing.T) {
	root := os.Getenv("MULTICA_TEST_PODMAN_PRIVATE_ROOT")
	if root == "" {
		t.Skip("set MULTICA_TEST_PODMAN_PRIVATE_ROOT to a disposable Podman graph root")
	}
	podman := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "podman", append([]string{"--remote=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("podman %s: %v: %s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if actual := podman("info", "--format", "{{.Store.GraphRoot}}"); actual != root || !strings.HasPrefix(root, os.TempDir()+"/") {
		t.Fatalf("expected a disposable graph root in the temp directory, got %q", actual)
	}
	if len(podman("ps", "--all", "--quiet")) != 0 || len(podman("volume", "ls", "--quiet")) != 0 {
		t.Fatal("the disposable store must start empty of containers and volumes")
	}

	runID := uuid.NewString()
	t.Setenv("MULTICA_TASK_ID", runID)
	t.Setenv("TEST_DB_ENGINE", "podman")
	t.Setenv("TEST_DB_MAX_SECONDS", "120")
	volume := podman("volume", "create")
	name := "test-db-gc-" + runID
	// The helper prints a URL with an ephemeral password. Keep it out of logs.
	if err := exec.CommandContext(t.Context(), "bash", "../../../scripts/test-db.sh", "start", name).Run(); err != nil {
		t.Fatalf("start test database: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/daemon/tasks/"+runID+"/gc-check" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"status":"cancelled"}`))
	}))
	defer srv.Close()
	d := &Daemon{client: NewClient(srv.URL), logger: slog.Default()}
	d.cleanFinishedPodmanTestDBs(t.Context())

	if got := podman("ps", "--all", "--quiet"); got != "" {
		t.Fatalf("finished run left a container: %s", got)
	}
	podman("volume", "exists", volume)
}
