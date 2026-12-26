package main

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/daemon"
)

// ciWaitHookCmd is the Claude Code PreToolUse hook the daemon installs in task
// settings. It denies Bash calls that wait on CI or repeat whole test suites, only in daemon task runs
// (MULTICA_TASK_CONFIG_ROOT set), and allows anything it cannot read. It
// matches what the daemon's watchdog matches, so a Bash poll is refused as one
// call here instead of ending the run there.
var ciWaitHookCmd = &cobra.Command{
	Use:    "ci-wait-hook",
	Short:  "Answer a Claude Code PreToolUse hook in daemon task runs",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		var in struct {
			ToolName  string `json:"tool_name"`
			ToolInput struct {
				Command string `json:"command"`
			} `json:"tool_input"`
		}
		if strings.TrimSpace(os.Getenv(cli.TaskConfigRootEnv)) == "" || json.NewDecoder(cmd.InOrStdin()).Decode(&in) != nil || in.ToolName != "Bash" {
			return nil
		}
		reason := daemon.PollingCommand(in.ToolInput.Command)
		if reason == "" {
			reason = ciguard.CheckWholeSuite(in.ToolInput.Command)
		}
		if reason != "" {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"hookSpecificOutput": map[string]any{
				"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason,
			}})
		}
		return nil
	},
}

func init() {
	rootCmd.AddCommand(ciWaitHookCmd)
}
