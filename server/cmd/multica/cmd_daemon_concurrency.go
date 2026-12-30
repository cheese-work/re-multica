package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/daemon"
	"github.com/multica-ai/multica/server/internal/daemon/controlauth"
)

var daemonConcurrencyCmd = &cobra.Command{
	Use:   "concurrency <max-tasks>",
	Short: "Change the running daemon's max concurrent tasks without a restart",
	Long: "Resizes the running daemon's task slots (1-100) and saves the value as this profile's\n" +
		"max_concurrent_tasks. Running tasks are never stopped: a lower limit takes effect as they\n" +
		"finish. A --max-concurrent-tasks flag or MULTICA_DAEMON_MAX_CONCURRENT_TASKS still wins on\n" +
		"the next start.",
	Args: cobra.ExactArgs(1),
	RunE: runDaemonConcurrency,
}

func runDaemonConcurrency(cmd *cobra.Command, args []string) error {
	if err := requireHumanLocalDaemonCommand(cmd, "daemon concurrency"); err != nil {
		return err
	}
	n, err := strconv.Atoi(args[0])
	if err != nil || n < 1 || n > 100 {
		return fmt.Errorf("max concurrent tasks must be an integer between 1 and 100, got %q", args[0])
	}
	profile := resolveProfile(cmd)
	port := resolveHealthPort(profile)
	probeCtx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
	health := checkDaemonHealthOnPort(probeCtx, port)
	cancel()
	if !daemonAlive(health) {
		return fmt.Errorf("daemon %s is not running; use `multica config set max_concurrent_tasks %d` instead", describeProfile(profile), n)
	}
	if err := daemonIdentityMismatch(health, profile, port); err != nil {
		return err
	}

	body, _ := json.Marshal(daemon.MaxConcurrentTasksRequest{MaxConcurrentTasks: n})
	reqCtx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/config/max-concurrent-tasks", port), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := authorizeDaemonControl(req, profile); err != nil {
		return err
	}
	client := controlauth.Client()
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("daemon concurrency request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("running daemon %s does not support live concurrency changes; restart it after `multica config set max_concurrent_tasks %d`", describeProfile(profile), n)
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("daemon concurrency request failed: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var out daemon.MaxConcurrentTasksResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "max_concurrent_tasks: %d -> %d (active: %d, zero tasks dropped)\n", out.PreviousMaxConcurrentTasks, out.MaxConcurrentTasks, out.ActiveTaskCount)
	return nil
}
