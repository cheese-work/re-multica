package daemon

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

func TestGCScratchRechecksCompletion(t *testing.T) {
	for _, mode := range []string{"quota", "ttl"} {
		t.Run(mode, func(t *testing.T) {
			for _, completion := range []string{"recent", "missing", "invalid", "old"} {
				t.Run(completion, func(t *testing.T) {
					d := newGCTestDaemon(t, nil)
					d.cfg.GCArtifactPatterns = DefaultGCArtifactPatterns
					meta := execenv.GCMeta{Kind: execenv.GCKindDoc, DocID: "doc", CompletedAt: time.Now().Add(-24 * time.Hour)}
					root := createTaskDir(t, d.cfg.WorkspacesRoot, "ws", "task", &meta)
					cache := filepath.Join(root, "workdir", ".cache", "scratch", "chrome", "data")
					writeFile(t, cache, 8)

					// This snapshot was eligible. A run can finish before the
					// mutation path takes its reservation.
					stale := meta
					switch completion {
					case "recent":
						meta.CompletedAt = time.Now()
					case "missing":
						meta.CompletedAt = time.Time{}
					}
					data, err := json.Marshal(meta)
					if err != nil {
						t.Fatal(err)
					}
					if completion == "invalid" {
						data = []byte("{")
					}
					if err := os.WriteFile(filepath.Join(root, ".gc_meta.json"), data, 0o600); err != nil {
						t.Fatal(err)
					}
					stats := &gcStats{byPattern: make(map[string]int)}
					rc := newGCRunContext(false, 1, nil)
					if mode == "quota" {
						d.evictQuotaArtifacts(t.Context(), root, newArtifactMatcher(d.cfg.GCArtifactPatterns, nil), rc, stats)
					} else {
						d.applyGCActionWithContext(t.Context(), root, gcActionCleanArtifacts, stats, &stale, gcRemovalDetails{}, rc)
					}
					_, err = os.Stat(cache)
					if completion == "old" {
						if !os.IsNotExist(err) {
							t.Fatalf("old cache should be removed, stat: %v", err)
						}
					} else if err != nil {
						t.Fatalf("cache should survive, stat: %v", err)
					}
				})
			}
		})
	}
}

func TestGCScratchKeepsBareRepository(t *testing.T) {
	d := newGCTestDaemon(t, nil)
	root := createTaskDir(t, d.cfg.WorkspacesRoot, "ws", "task", nil)
	scratch := filepath.Join(root, "workdir", ".cache", "scratch")
	cache := filepath.Join(scratch, "chrome", "data")
	writeFile(t, cache, 8)
	retained := []string{
		filepath.Join(scratch, "deliverable", "data"),
		filepath.Join(filepath.Dir(scratch), "chrome", "data"),
	}
	for _, path := range retained {
		writeFile(t, path, 8)
	}
	mirror := filepath.Join(scratch, "mirror.git")
	runGitForGC(t, "", "init", "--bare", mirror)
	tree := runGitForGC(t, mirror, "mktree")
	commit := runGitForGC(t, mirror, "-c", "commit.gpgsign=false", "commit-tree", tree, "-m", "local")
	runGitForGC(t, mirror, "update-ref", "HEAD", commit)

	d.cleanTaskArtifacts(t.Context(), root, DefaultGCArtifactPatterns)

	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("browser cache should be removed, stat: %v", err)
	}
	for _, path := range retained {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("unrecognized cache child should survive: %s: %v", path, err)
		}
	}
	if got := runGitForGC(t, mirror, "rev-parse", "HEAD"); got != commit {
		t.Fatalf("mirror HEAD = %s, want %s", got, commit)
	}
	runGitForGC(t, mirror, "fsck")
	if inspectTaskWorkdir(t.Context(), root).allCleanAndPushed() {
		t.Fatal("the bare repository should also prevent whole-task eviction")
	}
}

func TestGCScratchLooseRetention(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fixture uses GNU du")
	}
	const issueID = "88888888-8888-8888-8888-88888888888b"
	mux := http.NewServeMux()
	mux.HandleFunc("/api/daemon/issues/"+issueID+"/gc-check", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"status": "in_progress", "updated_at": time.Now()})
	})
	d := newGCTestDaemon(t, mux)
	d.cfg.GCArtifactPatterns = DefaultGCArtifactPatterns
	d.cfg.GCMaxBytes = 1
	meta := &execenv.GCMeta{IssueID: issueID, CompletedAt: time.Now().Add(-time.Hour)}
	root := createTaskDir(t, d.cfg.WorkspacesRoot, "ws", "kept", meta)
	active := createTaskDir(t, d.cfg.WorkspacesRoot, "ws", "active", meta)
	defer d.markActiveEnvRoot(active)()
	workdir := filepath.Join(root, "workdir")
	p := filepath.Join(workdir, "p")
	runs := filepath.Join(workdir, "runs")
	checkout := filepath.Join(workdir, "checkout")
	for _, path := range []string{p, runs, checkout, filepath.Join(active, "workdir", "p")} {
		writeFile(t, filepath.Join(path, "data"), 512*1024)
	}
	runGitForGC(t, checkout, "init")
	cache := filepath.Join(workdir, ".cache", "scratch", "chrome", "data")
	writeFile(t, cache, 4096)
	protected := []string{"output/screenshot.png", "logs/run.log", "workdir/p/db.sqlite", "workdir/p/vm.img", "workdir/runs/signing.key", "workdir/runs/capture.json"}
	for _, rel := range protected {
		writeFile(t, filepath.Join(root, rel), 4096)
	}
	out, err := exec.Command("du", "-s", "-B1", "-c", p, runs).Output()
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(out))
	want, err := strconv.ParseInt(fields[len(fields)-2], 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	var logs strings.Builder
	d.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	d.runGC(t.Context())
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Errorf("quota did not evict scratch: %v", err)
	}
	for _, rel := range append(protected, "workdir/p/data", "workdir/runs/data") {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Errorf("retained file %s: %v", rel, err)
		}
	}
	for _, line := range strings.Split(logs.String(), "\n") {
		if !strings.Contains(line, `"msg":"gc: retention"`) {
			continue
		}
		var event struct {
			Retained map[string]int64 `json:"retained_bytes"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		got := event.Retained["loose"]
		t.Logf("retention loose=%d bytes, du=%d bytes", got, want)
		if got < want-want/20 || got > want+want/20 {
			t.Errorf("loose = %d, want within 5%% of du = %d", got, want)
		}
		return
	}
	t.Fatal("missing gc: retention log")
}
