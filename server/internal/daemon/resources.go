package daemon

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// sampleDisk is nil on Windows.
var sampleDisk func(s protocol.Resources, root string)
var sampleDarwinResources = func(context.Context, protocol.Resources) {}

// resourceLoop leaves a sample for the next heartbeat every minute, and sizes
// the daemon's folders in the background every six hours.
func (d *Daemon) resourceLoop(ctx context.Context) {
	if !d.cfg.ResourceMetrics {
		return
	}
	go func() {
		for wait := 5 * time.Minute; sleepWithContext(ctx, wait) == nil; wait = 6 * time.Hour {
			start := time.Now()
			sizes := d.measureFolders(start.Add(10 * time.Minute))
			d.folderSizes.Store(&sizes)
			d.logger.Info("resources: folders sized", "folders", len(sizes), "duration", time.Since(start))
		}
	}()
	gpuExecutable, _ := exec.LookPath("nvidia-smi")
	var previousBusy, previousTotal float64
	for ctx.Err() == nil {
		s, total := d.sampleResources()
		busy := s["host_cpu_busy_seconds_total"]
		if previousTotal > 0 && total > previousTotal && busy >= previousBusy && busy-previousBusy <= total-previousTotal {
			s[protocol.HostCPUPercent] = 100 * (busy - previousBusy) / (total - previousTotal)
		}
		previousBusy, previousTotal = busy, total
		if gpuExecutable != "" {
			sampleGPU(ctx, s, gpuExecutable)
		}
		sampleDarwinResources(ctx, s)
		d.client.resources.Store(&s)
		_ = sleepWithContext(ctx, time.Minute)
	}
}

func (d *Daemon) sampleResources() (protocol.Resources, float64) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	s := protocol.Resources{
		"host_cpus":            float64(runtime.NumCPU()),
		"process_memory_bytes": float64(mem.Sys - mem.HeapReleased),
		"process_goroutines":   float64(runtime.NumGoroutine()),
	}
	cpuTotal := parseProc(s, func(name string) string {
		raw, _ := os.ReadFile("/proc/" + name)
		return string(raw)
	})
	if sampleDisk != nil {
		sampleDisk(s, d.cfg.WorkspacesRoot)
	}
	if sizes := d.folderSizes.Load(); sizes != nil {
		maps.Copy(s, *sizes)
	}
	return s, cpuTotal
}

// measureFolders sizes the folders this daemon and its runs write, one child
// at a time. Past the deadline a folder is left out, because a partial size
// reads as a shrinking folder. A child over the entry limit of one scan counts
// as far as it was read and adds to folder_children_truncated.
func (d *Daemon) measureFolders(deadline time.Time) protocol.Resources {
	profile, _ := cli.ProfileDir(d.cfg.Profile)
	machine, _ := cli.ProfileDir("")
	temp, _, _ := taskTempBaseDir()
	sizes := protocol.Resources{"folder_children_truncated": 0}
	for name, globs := range map[string][]string{
		"folder_workspaces_bytes":      {filepath.Join(d.cfg.WorkspacesRoot, "[^.]*", "*")},
		"folder_repo_cache_bytes":      {filepath.Join(d.cfg.WorkspacesRoot, reposDirName, "*", "*")},
		"folder_trash_bytes":           {filepath.Join(d.cfg.WorkspacesRoot, gcTrashDirName, "*")},
		"folder_task_temp_bytes":       {filepath.Join(temp, execenv.TaskTempDirPrefix+"*")},
		"folder_codex_sessions_bytes":  {filepath.Join(execenv.CodexSessionStoresDir(), "*", "*")},
		"folder_claude_projects_bytes": {filepath.Join(resolveDefaultClaudeConfigDir(), "projects", "*")},
		"folder_profile_sessions_bytes": {filepath.Join(profile, "hermes-sessions"), filepath.Join(profile, "dsh-sessions"),
			filepath.Join(profile, "reasonix-state"), filepath.Join(machine, "pi-sessions")},
	} {
		var total int64
		for _, glob := range globs {
			dirs, _ := filepath.Glob(glob)
			for _, dir := range dirs {
				size := measureDirFootprint(dir, deadline, nil)
				total += size.physicalBytes
				if size.truncated {
					sizes["folder_children_truncated"]++
				}
			}
		}
		if time.Now().Before(deadline) {
			sizes[name] = float64(total)
		}
	}
	return sizes
}

// parseProc adds what Linux keeps in /proc; elsewhere the files are empty.
func parseProc(s protocol.Resources, read func(name string) string) float64 {
	var cpuTotal float64
	var user, nice, system, idle, iowait, irq, softirq, steal, load float64
	if n, _ := fmt.Sscanf(read("stat"), "cpu %f %f %f %f %f %f %f %f", &user, &nice, &system, &idle, &iowait, &irq, &softirq, &steal); n == 8 {
		s["host_cpu_busy_seconds_total"] = (user + nice + system + irq + softirq + steal) / 100 // USER_HZ
		cpuTotal = s["host_cpu_busy_seconds_total"] + (idle+iowait)/100
	}
	if n, _ := fmt.Sscan(read("loadavg"), &load); n == 1 {
		s["host_load1"] = load
	}
	mem := map[string]float64{}
	for line := range strings.Lines(read("meminfo")) {
		var name string
		var kb float64
		_, _ = fmt.Sscan(line, &name, &kb)
		mem[name] = kb * 1024
	}
	if mem["MemTotal:"] > 0 {
		s["host_memory_total_bytes"] = mem["MemTotal:"]
		if available, ok := mem["MemAvailable:"]; ok {
			s["host_memory_available_bytes"] = available
		}
		s["host_swap_total_bytes"], s["host_swap_used_bytes"] = mem["SwapTotal:"], mem["SwapTotal:"]-mem["SwapFree:"]
	}
	return cpuTotal
}

// darwinCPUUsage reads the second summary from top's interval samples.
func darwinCPUUsage(output string) (float64, bool) {
	var summaries int
	var idle float64
	var valid bool
	for line := range strings.Lines(output) {
		if strings.HasPrefix(line, "CPU usage: ") {
			summaries++
			var user, system float64
			_, err := fmt.Sscanf(strings.TrimSpace(line), "CPU usage: %f%% user, %f%% sys, %f%% idle", &user, &system, &idle)
			valid = err == nil && idle >= 0 && idle <= 100
		}
	}
	return 100 - idle, summaries == 2 && valid
}
