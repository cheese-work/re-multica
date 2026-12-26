package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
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
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	// stdout/stderr intentionally discarded: neither becomes a model input,
	// a comment, or a log containing credentials.
	if err := cmd.Run(); err != nil {
		return errors.New("silent preflight failed; continuing provider launch")
	}
	return nil
}
