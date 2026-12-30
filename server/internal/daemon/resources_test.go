package daemon

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func resourceTestDaemon(t testing.TB, root string) *Daemon {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", filepath.Join(t.TempDir(), "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "claude"))
	t.Setenv("MULTICA_AGENT_TEMP_BASE", t.TempDir())
	return &Daemon{cfg: Config{WorkspacesRoot: root}, logger: slog.New(slog.DiscardHandler)}
}

func writeSized(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMeasureFoldersCountsOwnFoldersOnce(t *testing.T) {
	root := t.TempDir()
	d := resourceTestDaemon(t, root)
	writeSized(t, filepath.Join(root, "ws", "task", "a.bin"), 64<<10)
	writeSized(t, filepath.Join(root, ".repos", "ws", "r.git", "pack"), 128<<10)
	if err := os.Link(filepath.Join(root, "ws", "task", "a.bin"), filepath.Join(root, "ws", "task", "b.bin")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	outside := t.TempDir()
	writeSized(t, filepath.Join(outside, "big"), 1<<20)
	_ = os.Symlink(outside, filepath.Join(root, "ws", "link"))

	sizes := d.measureFolders(time.Now().Add(time.Minute))
	near := func(name string, want float64) {
		if got := sizes[name]; got < want || got >= want+(32<<10) {
			t.Errorf("%s = %v, want about %v", name, got, want)
		}
	}
	// The hard link counts once; .repos and the link target are not workspaces.
	near("folder_workspaces_bytes", 64<<10)
	near("folder_repo_cache_bytes", 128<<10)
	for name := range sizes {
		if protocol.ResourceGauges[name] == "" {
			t.Errorf("the server would drop %q", name)
		}
	}
}

func TestMeasureFoldersLeavesOutUnfinishedFolders(t *testing.T) {
	root := t.TempDir()
	d := resourceTestDaemon(t, root)
	writeSized(t, filepath.Join(root, "ws", "a"), 4096)
	if size, ok := d.measureFolders(time.Now().Add(-time.Second))["folder_workspaces_bytes"]; ok {
		t.Fatalf("size = %v; a partial size reads as a shrinking folder", size)
	}
}

func TestSampleResources(t *testing.T) {
	d := resourceTestDaemon(t, t.TempDir())
	d.folderSizes.Store(&protocol.Resources{"folder_trash_bytes": 7})
	s, _ := d.sampleResources()
	for name, v := range s {
		if protocol.ResourceGauges[name] == "" || v < 0 {
			t.Errorf("sample holds %q = %v", name, v)
		}
	}
	want := []string{"host_cpus", "process_memory_bytes", "process_goroutines", "folder_trash_bytes"}
	if runtime.GOOS != "windows" {
		want = append(want, "host_disk_total_bytes", "host_disk_free_bytes")
	}
	if runtime.GOOS == "linux" {
		want = append(want, "host_cpu_busy_seconds_total", "host_load1", "host_memory_total_bytes", "host_memory_available_bytes", "host_swap_used_bytes")
	}
	for _, name := range want {
		if _, ok := s[name]; !ok {
			t.Errorf("sample misses %q: %v", name, s)
		}
	}
	if s["host_memory_available_bytes"] > s["host_memory_total_bytes"] || s["host_disk_free_bytes"] > s["host_disk_total_bytes"] {
		t.Errorf("available exceeds total: %v", s)
	}
}

func TestParseProc(t *testing.T) {
	s := protocol.Resources{}
	files := map[string]string{
		"stat":    "cpu  100 200 300 400 500 10 20 70 9 9\ncpu0 1 1\n",
		"loadavg": "1.50 1.0 0.5 2/99 7\n",
		"meminfo": "MemTotal:       100 kB\nMemAvailable:    40 kB\nSwapTotal: 8 kB\nSwapFree: 1 kB\nHugePages_Total: 0\n",
	}
	if total := parseProc(s, func(name string) string { return files[name] }); total != 16 {
		t.Errorf("total CPU seconds = %v, want 16", total)
	}
	for name, want := range map[string]float64{
		"host_cpu_busy_seconds_total": 7, // without idle, iowait and guest
		"host_load1":                  1.5,
		"host_memory_total_bytes":     100 << 10,
		"host_memory_available_bytes": 40 << 10,
		"host_swap_used_bytes":        7 << 10,
	} {
		if s[name] != want {
			t.Errorf("%s = %v, want %v", name, s[name], want)
		}
	}
	empty := protocol.Resources{}
	parseProc(empty, func(string) string { return "" })
	if len(empty) != 0 {
		t.Errorf("unreadable files gave %v", empty)
	}
}

func TestResourceMetricsOffByDefault(t *testing.T) {
	d := New(Config{WorkspacesRoot: t.TempDir()}, slog.New(slog.DiscardHandler))
	d.resourceLoop(t.Context()) // returns at once when off
	if s := d.client.takeResources(); s != nil {
		t.Fatalf("a daemon with resource metrics off sampled %v", s)
	}
}

// Both transports a current server accepts send a sample on one request, then none until the next: a
// daemon with 50 runtimes must not repeat it 50 times per beat.
func TestHeartbeatsCarryOneResourceSample(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, string(body))
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()
	d := New(Config{ServerBaseURL: srv.URL, WorkspacesRoot: t.TempDir()}, slog.New(slog.DiscardHandler))
	for name, send := range map[string]func(){
		"batch": func() { _, _ = d.client.SendHeartbeatBatch(t.Context(), []string{"rt"}, "") },
		"websocket": func() {
			writes := make(chan *wsOutbound, 1)
			d.sendWSHeartbeats(t.Context(), []string{"rt"}, writes)
			bodies = append(bodies, string((<-writes).data))
		},
	} {
		bodies = nil
		d.client.resources.Store(&protocol.Resources{"host_cpus": 8})
		send()
		send()
		const sample = `"resources":{"host_cpus":8}`
		if len(bodies) != 2 || !strings.Contains(bodies[0], sample) || strings.Contains(bodies[1], "resources") {
			t.Errorf("%s: bodies = %v, want the sample on the first beat only", name, bodies)
		}
	}
}

func BenchmarkSampleResources(b *testing.B) {
	d := resourceTestDaemon(b, b.TempDir())
	for b.Loop() {
		d.sampleResources()
	}
}

func TestDarwinCPUUsage(t *testing.T) {
	first := "CPU usage: 1.5% user, 3.0% sys, 95.5% idle\n"
	second := "CPU usage: 20.0% user, 12.0% sys, 68.0% idle\n"
	if usage, ok := darwinCPUUsage(first + second); !ok || usage != 32 {
		t.Fatalf("usage = %v, measured = %v", usage, ok)
	}
	for _, output := range []string{first, first + "CPU usage: unavailable\n"} {
		if usage, ok := darwinCPUUsage(output); ok {
			t.Fatalf("incomplete or invalid input reported %v", usage)
		}
	}
}
