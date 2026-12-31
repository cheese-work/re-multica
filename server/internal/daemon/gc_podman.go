package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	podmanTestDBLabel = "io.multica.test-db"
	podmanRunLabel    = "io.multica.run-id"
)

func (d *Daemon) cleanFinishedPodmanTestDBs(parent context.Context) {
	if d.client == nil || runtime.GOOS != "linux" {
		return
	}
	podman, err := exec.LookPath("podman")
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()

	filter := "label=" + podmanTestDBLabel + "=true"
	checked := make(map[string]bool)
	terminal := func(labels map[string]string) bool {
		id := labels[podmanRunLabel]
		parsed, err := uuid.Parse(id)
		if labels[podmanTestDBLabel] != "true" || err != nil || parsed.String() != id {
			return false
		}
		if done, ok := checked[id]; ok {
			return done
		}
		d.taskSummariesMu.Lock()
		_, active := d.activeTaskSummaries[id]
		d.taskSummariesMu.Unlock()
		if active {
			checked[id] = false
			return false
		}
		status, err := d.client.GetTaskGCCheck(ctx, id)
		done := err == nil && isAgentTaskTerminal(status.Status)
		checked[id] = done
		return done
	}

	out, err := exec.CommandContext(ctx, podman, "--remote=false", "ps", "--all", "--no-trunc", "--filter", filter, "--format", "json").Output()
	var containers []struct {
		ID     string
		Labels map[string]string
	}
	if err != nil || json.Unmarshal(out, &containers) != nil {
		d.logger.Debug("gc: could not list Podman test databases", "error", err)
		return
	}

	for _, container := range containers {
		if len(container.ID) != 64 || strings.Trim(container.ID, "0123456789abcdef") != "" || !terminal(container.Labels) {
			continue
		}
		// Stopping an auto-remove container can implicitly delete anonymous
		// mounts. The helper uses tmpfs. Leave any auto-remove volume mounts alone.
		out, err := exec.CommandContext(ctx, podman, "--remote=false", "container", "inspect", container.ID).Output()
		var info []struct {
			HostConfig *struct{ AutoRemove bool }
			Mounts     []struct{ Type string }
		}
		if err != nil || json.Unmarshal(out, &info) != nil || len(info) != 1 || info[0].HostConfig == nil {
			continue
		}
		if info[0].HostConfig.AutoRemove {
			hasVolume := false
			for _, mount := range info[0].Mounts {
				hasVolume = hasVolume || mount.Type == "volume"
			}
			if hasVolume {
				continue
			}
		}
		if err := exec.CommandContext(ctx, podman, "--remote=false", "container", "stop", "--ignore", container.ID).Run(); err != nil {
			d.logger.Warn("gc: could not stop finished Podman test database", "id", container.ID, "error", err)
			continue
		}
		if err := exec.CommandContext(ctx, podman, "--remote=false", "container", "rm", "--ignore", container.ID).Run(); err != nil {
			d.logger.Warn("gc: could not remove finished Podman test database", "id", container.ID, "error", err)
		}
	}
	d.pruneFinishedPodmanVolumes(ctx, podman, filter, terminal)
}

func (d *Daemon) pruneFinishedPodmanVolumes(ctx context.Context, podman, filter string, terminal func(map[string]string) bool) {
	out, err := exec.CommandContext(ctx, podman, "--remote=false", "version", "--format", "{{.Client.Version}}").Output()
	major, _, _ := strings.Cut(strings.TrimSpace(string(out)), ".")
	version, parseErr := strconv.Atoi(major)
	// Podman < 6 volume prune can remove named volumes even without --all.
	// Names that look random do not prove a volume was created anonymously.
	if err != nil || parseErr != nil || version < 6 {
		return
	}
	out, err = exec.CommandContext(ctx, podman, "--remote=false", "volume", "ls", "--filter", filter, "--format", "json").Output()
	var volumes []struct{ Labels map[string]string }
	if err != nil || json.Unmarshal(out, &volumes) != nil {
		return
	}
	pruned := make(map[string]bool)
	for _, volume := range volumes {
		run := volume.Labels[podmanRunLabel]
		if pruned[run] || !terminal(volume.Labels) {
			continue
		}
		pruned[run] = true
		// Podman itself enforces anonymous and unused, including if a
		// container attaches the volume between enumeration and pruning.
		cmd := exec.CommandContext(ctx, podman, "--remote=false", "volume", "prune", "--filter", filter, "--filter", "label="+podmanRunLabel+"="+run)
		cmd.Stdin = strings.NewReader("y\n")
		if err := cmd.Run(); err != nil {
			d.logger.Warn("gc: could not prune finished Podman test volumes", "run", run, "error", err)
		}
	}
}

// PodmanStoreSize measures allocated bytes once for the local store, including
// files owned by mapped users. A missing tool or incomplete walk yields nil.
func PodmanStoreSize(parent context.Context) *int64 {
	if runtime.GOOS != "linux" {
		return nil
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	podman, err := exec.LookPath("podman")
	if err != nil {
		return nil
	}
	out, err := exec.CommandContext(ctx, podman, "--remote=false", "info", "--format", "{{.Store.GraphRoot}}").Output()
	root := strings.TrimSpace(string(out))
	if err != nil || !filepath.IsAbs(root) || filepath.Clean(root) == "/" {
		return nil
	}
	args := []string{"du", "-sx", "-B1", "--", root}
	if os.Geteuid() == 0 {
		out, err = exec.CommandContext(ctx, args[0], args[1:]...).Output()
	} else {
		out, err = exec.CommandContext(ctx, podman, append([]string{"--remote=false", "unshare"}, args...)...).Output()
	}
	size, _, ok := bytes.Cut(out, []byte("\t"))
	n, parseErr := strconv.ParseInt(string(size), 10, 64)
	if err != nil || !ok || parseErr != nil || n < 0 {
		return nil
	}
	return &n
}
