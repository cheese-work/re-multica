//go:build unix

package updatetx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/controlauth"
)

// Systemd supervises a managed daemon that runs as a systemd user unit on
// unified cgroups. All paths are absolute and Live is not a symlink.
type Systemd struct {
	Unit, Health  string // unit name and the daemon's /health URL
	Journal, Live string
	ControlDir    string
	Guard         string // if set, the only executable ExecStartPre may guard with
}

var (
	systemctl = func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // a stop of the helper must not kill it
		return cmd.CombinedOutput()
	}
	cgroupRoot = "/sys/fs/cgroup"
	pollEvery  = 200 * time.Millisecond
	hostOS     = runtime.GOOS
)

type health struct {
	Status string `json:"status"`
	PID    int    `json:"pid"`
	Ready  string `json:"update_ready"`
	Drain  bool   `json:"update_drain"`
	Ack    *Ack   `json:"update_ack"`
}

func readHealth(ctx context.Context, url string) (h health, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return h, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return h, err
	}
	defer res.Body.Close()
	return h, json.NewDecoder(res.Body).Decode(&h)
}

// show returns effective unit properties; a repeated one keeps a line per value.
func (s Systemd) show(ctx context.Context, names string) (map[string]string, error) {
	out, err := systemctl(ctx, "show", "--property="+names, s.Unit)
	if err != nil {
		return nil, fmt.Errorf("update: systemctl show %s: %w: %s", s.Unit, err, strings.TrimSpace(string(out)))
	}
	props := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok && value != "" {
			props[key] += value + "\n"
		}
	}
	return props, nil
}

// Preflight refuses an installation the transaction cannot keep safe, or a
// daemon that would never acknowledge a new release.
func (s Systemd) Preflight(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if hostOS != "linux" {
		return fmt.Errorf("update: unsupported host %s: only a systemd user unit on Linux is supported, launchd is not yet", hostOS)
	}
	if _, err := os.Stat(filepath.Join(cgroupRoot, "cgroup.controllers")); err != nil {
		return fmt.Errorf("update: unified cgroups are required: %w", err)
	}
	live, err := checkPaths(s.Live, s.Journal)
	if err != nil {
		return err
	}
	props, err := s.show(ctx, "LoadState,KillMode,ExecStart,ExecStartPre,MainPID")
	if err != nil {
		return err
	}
	if strings.TrimSpace(props["LoadState"]) != "loaded" {
		return fmt.Errorf("update: %s is not a loaded systemd user unit", s.Unit)
	}
	if mode := strings.TrimSpace(props["KillMode"]); mode != "control-group" && mode != "mixed" {
		return fmt.Errorf("update: %s has KillMode=%s; a stop must leave no process", s.Unit, mode)
	}
	if start := props["ExecStart"]; strings.Count(start, "\n") != 1 || !strings.Contains(start, "path="+s.Live+" ;") {
		return fmt.Errorf("update: %s does not start %s", s.Unit, s.Live)
	}
	guarded := false
	for _, pre := range strings.Split(props["ExecStartPre"], "\n") {
		path, _, _ := strings.Cut(strings.TrimPrefix(pre, "{ path="), " ;")
		info, err := os.Stat(path) // a pinned copy: a candidate cannot vouch for itself
		if want, werr := os.Stat(s.Guard); s.Guard != "" && (werr != nil || !os.SameFile(info, want)) {
			continue
		}
		guarded = guarded || err == nil && !os.SameFile(info, live) && strings.Contains(pre, "ignore_errors=no") &&
			strings.Contains(pre, " daemon update-guard --journal "+s.Journal+" --live "+s.Live+" ;")
	}
	if !guarded {
		return fmt.Errorf("update: %s has no launch guard run by a pinned copy", s.Unit)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(props["MainPID"]))
	return checkDaemon(ctx, s.Health, s.Journal, s.Unit, pid)
}

func checkPaths(live, journal string) (os.FileInfo, error) {
	info, err := os.Lstat(live)
	if err != nil || !info.Mode().IsRegular() || !filepath.IsAbs(live) || !filepath.IsAbs(journal) {
		return nil, fmt.Errorf("update: live binary and journal must be absolute paths, the binary a regular file: %w", err)
	}
	return info, nil
}

// checkDaemon binds the managed drain interface to the supervised daemon.
func checkDaemon(ctx context.Context, url, journal, unit string, pid int) error {
	h, err := readHealth(ctx, url)
	switch {
	case err != nil:
		return fmt.Errorf("update: the daemon does not answer: %w", err)
	case pid == 0 || h.PID != pid:
		return fmt.Errorf("update: the daemon on %s is not the one %s runs", url, unit)
	case h.Status != "running" || h.Ready != journal:
		return errors.New("update: the daemon cannot acknowledge a release: it needs this journal, a runtime, and a recent server answer for each")
	case !h.Drain:
		return errors.New("update: upgrade the running daemon before enabling managed drains")
	}
	return nil
}

func (s Systemd) Drain(ctx context.Context, id string) error {
	mainPID := func() (int, error) {
		props, err := s.show(ctx, "MainPID")
		pid, _ := strconv.Atoi(strings.TrimSpace(props["MainPID"]))
		return pid, err
	}
	pid, err := mainPID()
	if err != nil {
		return err
	}
	if err := drainDaemon(ctx, s.Health, strconv.Itoa(pid), id, s.ControlDir); err != nil {
		return err
	}
	if current, err := mainPID(); err != nil || current != pid {
		return fmt.Errorf("update: supervised daemon changed during drain: %w", err)
	}
	return checkDaemon(ctx, s.Health, s.Journal, s.Unit, pid)
}

func drainDaemon(ctx context.Context, healthURL, pid, id, controlDir string) error {
	if pid == "" || pid == "0" {
		return errors.New("update: no supervised daemon to drain")
	}
	endpoint, err := url.Parse(healthURL)
	if err != nil {
		return err
	}
	endpoint.Path, endpoint.RawPath, endpoint.RawQuery = "/update-drain", "", ""
	// Leave the daemon time to return its own bounded drain decision.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute+10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Multica-Update-Attempt", id)
	req.Header.Set("X-Multica-Daemon-Pid", pid)
	if err := controlauth.Authorize(req, controlDir); err != nil {
		return err
	}
	client := controlauth.Client()
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusNoContent:
		return nil
	case http.StatusConflict:
		return ErrNotIdle
	default:
		return fmt.Errorf("update: drain returned HTTP %d", res.StatusCode)
	}
}

// Stop returns only when the unit's control group holds no process.
func (s Systemd) Stop(ctx context.Context) error {
	props, err := s.show(ctx, "ControlGroup")
	if err != nil {
		return err
	}
	if out, err := systemctl(ctx, "stop", s.Unit); err != nil {
		return fmt.Errorf("update: stop %s: %w: %s", s.Unit, err, out)
	}
	group := strings.TrimSpace(props["ControlGroup"])
	for group != "" {
		events, err := os.ReadFile(filepath.Join(cgroupRoot, group, "cgroup.events"))
		if errors.Is(err, fs.ErrNotExist) || err == nil && strings.Contains(string(events), "populated 0") {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("update: %s still has processes: %w", s.Unit, ctx.Err())
		case <-time.After(pollEvery):
		}
	}
	return nil
}

// Start clears the start limit a crashing candidate may have used up.
func (s Systemd) Start(ctx context.Context) error {
	_, _ = systemctl(ctx, "reset-failed", s.Unit) // fails when there is nothing to reset
	if out, err := systemctl(ctx, "start", s.Unit); err != nil {
		return fmt.Errorf("update: start %s: %w: %s", s.Unit, err, out)
	}
	return nil
}

// Healthy waits for the daemon's acknowledgement of this attempt.
func (s Systemd) Healthy(ctx context.Context, attemptID string) (Ack, error) {
	return awaitAck(ctx, s.Health, attemptID)
}

func awaitAck(ctx context.Context, url, attemptID string) (Ack, error) {
	for {
		h, err := readHealth(ctx, url)
		if err == nil && h.Ack != nil && h.Ack.AttemptID == attemptID {
			return *h.Ack, nil
		}
		select {
		case <-ctx.Done():
			return Ack{}, fmt.Errorf("update: no acknowledgement: %w", errors.Join(ctx.Err(), err))
		case <-time.After(pollEvery):
		}
	}
}
