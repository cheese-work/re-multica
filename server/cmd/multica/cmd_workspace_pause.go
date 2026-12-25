package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

var workspacePauseCmd = &cobra.Command{
	Use:   "pause [workspace-id|slug|prefix]",
	Short: "Pause agent runs (admin/owner only)",
	Long: "Stops new automatic agent runs in the workspace, including runs that assigning an " +
		"issue would start. Runs already running or queued keep going, and your own @mention or " +
		"\"wake now\" still works. Skipped runs are not run later; one-time wakeups are kept and " +
		"retried. Without --for or --until the pause lasts until 'multica workspace resume'.",
	Example: "  multica workspace pause --reason \"fixing CI\" --for 2h\n" +
		"  multica workspace pause my-team --until 2030-01-02T09:00:00+07:00",
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		pause, err := buildDispatchPause(cmd, time.Now())
		if err != nil {
			return err
		}
		return setDispatchPause(cmd, args, pause)
	},
}

var workspaceResumeCmd = &cobra.Command{
	Use:   "resume [workspace-id|slug|prefix]",
	Short: "Resume paused agent runs (admin/owner only)",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return setDispatchPause(cmd, args, nil)
	},
}

func init() {
	workspaceCmd.AddCommand(workspacePauseCmd)
	workspaceCmd.AddCommand(workspaceResumeCmd)
	addDispatchPauseFlags(workspacePauseCmd)
}

func addDispatchPauseFlags(cmd *cobra.Command) {
	cmd.Flags().String("reason", "", "Why runs are paused, shown to everyone in the workspace")
	cmd.Flags().Duration("for", 0, "End the pause after this long, such as 30m or 2h")
	cmd.Flags().String("until", "", "End the pause at this time (RFC3339)")
}

// dispatchPauseKeys are the pause part of settings.dispatch (service.DispatchPolicy).
var dispatchPauseKeys = []string{"paused", "paused_reason", "paused_until"}

// buildDispatchPause turns the pause flags into the keys to set.
func buildDispatchPause(cmd *cobra.Command, now time.Time) (map[string]any, error) {
	pause := map[string]any{"paused": true}
	if reason, _ := cmd.Flags().GetString("reason"); strings.TrimSpace(reason) != "" {
		pause["paused_reason"] = strings.TrimSpace(reason)
	}
	hasFor, hasUntil := cmd.Flags().Changed("for"), cmd.Flags().Changed("until")
	var end time.Time
	switch {
	case hasFor && hasUntil:
		return nil, fmt.Errorf("use --for or --until, not both")
	case hasFor:
		d, _ := cmd.Flags().GetDuration("for")
		if d <= 0 {
			return nil, fmt.Errorf("--for must be positive")
		}
		end = now.Add(d)
	case hasUntil:
		raw, _ := cmd.Flags().GetString("until")
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return nil, fmt.Errorf("--until must be an RFC3339 time: %w", err)
		}
		if !t.After(now) {
			return nil, fmt.Errorf("--until must be in the future")
		}
		end = t
	default:
		return pause, nil
	}
	pause["paused_until"] = end.UTC().Format(time.RFC3339)
	return pause, nil
}

// setDispatchPause writes the pause, or removes it when pause is nil. The server
// replaces settings as a whole, so the stored ones are read and sent back.
func setDispatchPause(cmd *cobra.Command, args []string, pause map[string]any) error {
	wsID, err := resolveWorkspaceArg(cmd, args)
	if err != nil {
		return err
	}
	if wsID == "" {
		return fmt.Errorf("workspace ID is required: pass an id/slug/prefix as argument or set MULTICA_WORKSPACE_ID")
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var ws struct {
		Settings map[string]json.RawMessage `json:"settings"`
	}
	if err := client.GetJSON(ctx, "/api/workspaces/"+wsID, &ws); err != nil {
		return fmt.Errorf("read workspace settings: %w", err)
	}
	settings, err := withDispatchPause(ws.Settings, pause)
	if err != nil {
		return err
	}
	if err := client.PatchJSON(ctx, "/api/workspaces/"+wsID, map[string]any{"settings": settings}, nil); err != nil {
		return fmt.Errorf("update workspace: %w", err)
	}
	switch {
	case pause == nil:
		fmt.Fprintln(os.Stdout, "Agent runs resumed.")
	case pause["paused_until"] != nil:
		fmt.Fprintf(os.Stdout, "Agent runs paused until %s.\n", pause["paused_until"])
	default:
		fmt.Fprintln(os.Stdout, "Agent runs paused until resumed.")
	}
	return nil
}

// withDispatchPause changes only the pause keys. Every other value is passed
// through as the server sent it.
func withDispatchPause(settings map[string]json.RawMessage, pause map[string]any) (map[string]any, error) {
	next := map[string]any{}
	for k, v := range settings {
		next[k] = v
	}
	dispatch := map[string]any{}
	var stored map[string]json.RawMessage
	// A dispatch value that is not an object holds no rules to keep.
	if raw := settings["dispatch"]; raw != nil && json.Unmarshal(raw, &stored) != nil {
		if pause == nil {
			return nil, fmt.Errorf("settings.dispatch is not an object; runs are not paused")
		}
	}
	for k, v := range stored {
		dispatch[k] = v
	}
	for _, k := range dispatchPauseKeys {
		delete(dispatch, k)
	}
	for k, v := range pause {
		dispatch[k] = v
	}
	if len(dispatch) > 0 {
		next["dispatch"] = dispatch
	} else {
		delete(next, "dispatch")
	}
	return next, nil
}
