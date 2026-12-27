package main

import (
	"fmt"
	"net/http"

	"github.com/spf13/cobra"
)

func init() { addRuntimeActions(runtimeCmd) }

func addRuntimeActions(runtime *cobra.Command) {
	addAction(runtime, "restart <runtime-id>", "Restart the daemon behind a runtime", 1, runRuntimeRestart)
	addAction(runtime, "cancel-restart <runtime-id> <restart-id>", "Cancel a queued daemon restart", 2,
		func(cmd *cobra.Command, args []string) error {
			return oneRequest(cmd, http.MethodPost, apiPath("/api/runtimes/%s/restart/%s/cancel", args...), nil, "Restart canceled.")
		})
	addAction(runtime, "cancel-update <runtime-id> <update-id>", "Cancel a pending CLI update", 2,
		func(cmd *cobra.Command, args []string) error {
			return oneRequest(cmd, http.MethodPost, apiPath("/api/runtimes/%s/update/%s/cancel", args...), nil, "Update canceled.")
		})
	limits := addAction(runtime, "rate-limits [runtime-id]", "Show provider rate limits", 1,
		func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return oneRequest(cmd, http.MethodGet, "/api/runtimes/rate-limits", nil, "")
			}
			return getAction("/api/runtimes/%s/rate-limits")(cmd, args)
		})
	limits.Args = cobra.MaximumNArgs(1)
}

// The server only queues a restart that names the daemon boot and the last
// operation the caller saw, so read both first.
func runRuntimeRestart(cmd *cobra.Command, args []string) error {
	client, ctx, cancel, err := apiSession(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	path := apiPath("/api/runtimes/%s/restart", args...)
	var state struct {
		Instance *struct {
			ID string `json:"id"`
		} `json:"instance"`
		Operation *struct {
			ID string `json:"id"`
		} `json:"operation"`
	}
	if err := client.GetJSON(ctx, path, &state); err != nil {
		return fmt.Errorf("read restart state: %w", err)
	}
	if state.Instance == nil || state.Instance.ID == "" {
		return fmt.Errorf("this daemon cannot be restarted from here: it is offline or too old to report itself")
	}
	body := map[string]string{"instance_id": state.Instance.ID, "previous_id": ""}
	if state.Operation != nil {
		body["previous_id"] = state.Operation.ID
	}
	return sendAndPrint(ctx, cmd, client, http.MethodPost, path, body, "")
}
