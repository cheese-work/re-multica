package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/daemon"
	"github.com/multica-ai/multica/server/internal/daemon/controlauth"
)

// rollingDrainEnv opts a managed install into the rolling drain: the generated
// systemd unit then uses KillMode=process so a drained predecessor's exit
// never takes the successor or its tasks down with it. Off by default.
const rollingDrainEnv = "MULTICA_DAEMON_ROLLING_DRAIN"

var daemonDrainCmd = &cobra.Command{
	Use:   "drain",
	Short: "Stop claiming work and let running tasks finish, so a new daemon can take over",
	Long: "Turns the running daemon into a drain-only predecessor: it stops claiming, keeps\n" +
		"reporting for the tasks it owns, releases the profile lock and exits once they finish.\n" +
		"Nothing is killed. Start the replacement with 'multica daemon start' afterwards; it\n" +
		"claims at once and leaves the predecessor's slots free. If the handoff fails, run\n" +
		"'multica daemon drain --cancel <ID>' before the replacement starts to resume claiming.\n\n" +
		"If no replacement holds the profile lock after five minutes, claiming resumes\n" +
		"automatically. This checks current ownership, even if a replacement started and stopped.\n" +
		"The deadline is tried once; if the lock is held then, later resumption needs --cancel.\n" +
		"Running tasks are kept alive even if ownership cannot be reacquired.\n\n" +
		"A claim that is in flight or being recovered defers the drain; --wait retries it.",
	RunE: runDaemonDrain,
}

func init() {
	daemonDrainCmd.Flags().String("cancel", "", "Resume claiming for the given drain ID after a failed handoff")
	daemonDrainCmd.Flags().Duration("wait", 30*time.Second, "How long to retry while the drain is deferred")
	daemonCmd.AddCommand(daemonDrainCmd)
}

func runDaemonDrain(cmd *cobra.Command, _ []string) error {
	profile := resolveProfile(cmd)
	id, _ := cmd.Flags().GetString("cancel")
	wait, _ := cmd.Flags().GetDuration("wait")
	method := http.MethodPost
	if cmd.Flags().Changed("cancel") {
		if id == "" {
			return fmt.Errorf("--cancel requires a drain ID")
		}
		method = http.MethodDelete
	}
	port := resolveHealthPort(profile)
	deadline := time.Now().Add(wait)
	for {
		res, code, err := requestDaemonDrain(profile, method, port, id)
		if err != nil {
			return fmt.Errorf("daemon %s is not reachable: %w", describeProfile(profile), err)
		}
		switch {
		case code == http.StatusOK && res.Status == "resumed":
			fmt.Fprintln(cmd.OutOrStdout(), "Claiming resumed.")
			return nil
		case code == http.StatusOK:
			fmt.Fprintf(cmd.OutOrStdout(), "Draining: %d task(s) still running. Start the replacement daemon now.\nDrain ID: %s\n", res.ActiveTasks, res.DrainID)
			return nil
		case res.Status == "deferred" && time.Now().Before(deadline):
			time.Sleep(time.Second)
		default:
			return fmt.Errorf("drain %s: %s", res.Status, res.Reason)
		}
	}
}

func requestDaemonDrain(profile, method string, port int, id string) (daemon.DrainResult, int, error) {
	var res daemon.DrainResult
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, fmt.Sprintf("http://127.0.0.1:%d/drain", port), nil)
	if err != nil {
		return res, 0, err
	}
	req.Header.Set("X-Multica-Drain-ID", id)
	if err := authorizeDaemonControl(req, profile); err != nil {
		return res, 0, err
	}
	client := controlauth.Client()
	resp, err := client.Do(req)
	if err != nil {
		return res, 0, err
	}
	defer resp.Body.Close()
	err = json.NewDecoder(resp.Body).Decode(&res)
	return res, resp.StatusCode, err
}

// daemonDrainOptions wires the drain to this process's profile lock. lock is
// the pointer runDaemonForeground closes on exit, so a released lock is nil.
func daemonDrainOptions(profile string, lock **os.File) daemon.DrainOptions {
	return daemon.DrainOptions{
		Release: func() error {
			if err := drainSupervisorSafe(profile); err != nil {
				return err
			}
			if *lock != nil {
				_ = (*lock).Close()
				*lock = nil
			}
			return nil
		},
		Reacquire: func() error {
			f, ok, err := tryLockDaemonProfile(daemonLockPath(profile))
			if err != nil || !ok {
				return fmt.Errorf("profile lock unavailable")
			}
			*lock = f
			return nil
		},
	}
}
