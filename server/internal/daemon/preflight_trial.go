package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// silentPreflight is an operator-installed, time-limited experiment. It never
// executes a script selected by an issue, custom_env, or an untrusted checkout.
func silentPreflight(ctx context.Context, project, issue, task, dir string, env map[string]string, now time.Time) error {
	script := os.Getenv("MULTICA_PREFLIGHT_SCRIPT")
	start, e1 := time.Parse(time.RFC3339, os.Getenv("MULTICA_PREFLIGHT_START"))
	end, e2 := time.Parse(time.RFC3339, os.Getenv("MULTICA_PREFLIGHT_UNTIL"))
	if script == "" || project == "" || issue == "" || project != os.Getenv("MULTICA_PREFLIGHT_PROJECT") ||
		e1 != nil || e2 != nil || now.Before(start) || !now.Before(end) ||
		end.Sub(start) != 7*24*time.Hour {
		return nil
	}
	if !filepath.IsAbs(script) {
		return errors.New("preflight script must be an operator-installed absolute path")
	}
	logDir := os.Getenv("MULTICA_PREFLIGHT_LOG_DIR")
	if !filepath.IsAbs(logDir) || !filepath.IsLocal(issue) || filepath.Base(issue) != issue || !filepath.IsLocal(project) || filepath.Base(project) != project {
		return errors.New("preflight needs an absolute operator log directory and safe identifiers")
	}
	if rel, err := filepath.Rel(dir, logDir); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return errors.New("preflight log must be outside the task workdir")
	}
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return errors.New("preflight log directory unavailable")
	}
	if info, err := os.Stat(logDir); err != nil || info.Mode().Perm()&0077 != 0 {
		return errors.New("preflight log directory must be private")
	}
	target := filepath.Join(logDir, project+"_"+issue+".json")
	if _, err := os.Stat(target); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return errors.New("preflight log unreadable")
	}
	bounded, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(bounded, "python3", script, "record", issue, task,
		start.Format(time.RFC3339), end.Format(time.RFC3339))
	cmd.Dir = dir
	// Do not inherit the daemon token or ambient host credentials. Only use the
	// task's managed auth environment plus basic executable/home discovery.
	cmd.Env = []string{}
	for _, key := range []string{"PATH", "HOME", "SYSTEMROOT"} {
		if _, ok := env[key]; !ok {
			if value := os.Getenv(key); value != "" {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
		}
	}
	for key, value := range env {
		if strings.HasPrefix(strings.ToUpper(key), "MULTICA_PREFLIGHT_") {
			continue
		}
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	// Capture stdout only inside the daemon. No observation or log path enters
	// task metadata, provider environment, or execution messages.
	data, err := cmd.Output()
	if err != nil {
		return errors.New("silent preflight failed; continuing provider launch")
	}
	if len(data) == 0 {
		return nil
	} // Not an eligible first turn.
	var record struct {
		Issue, Task, Phase, Start, End string
		Report                         map[string]json.RawMessage
	}
	if len(data) > 1<<20 || json.Unmarshal(data, &record) != nil || record.Issue != issue || record.Task != task || record.Phase != "before_provider_turn" || record.Start != start.Format(time.RFC3339) || record.End != end.Format(time.RFC3339) || record.Report == nil {
		return errors.New("preflight returned an invalid observation")
	}
	// Publish one complete immutable file. A crash can leave only an ignored
	// temporary file; concurrent retries cannot replace a recorded observation.
	file, err := os.CreateTemp(logDir, ".preflight-*.tmp")
	if err != nil {
		return errors.New("preflight log create failed")
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(data); err != nil {
		return errors.New("preflight log write failed")
	}
	if err := file.Sync(); err != nil {
		return errors.New("preflight log sync failed")
	}
	if err := file.Close(); err != nil {
		return errors.New("preflight log close failed")
	}
	if err := os.Link(file.Name(), target); err != nil && !os.IsExist(err) {
		return errors.New("preflight log publish failed")
	}
	return nil
}
