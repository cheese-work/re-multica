package main

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/internal/cli"
)

// ciWaitHookCmd is the Claude Code PreToolUse hook the daemon installs in task
// settings. It denies Bash calls that wait on CI, only in daemon task runs
// (MULTICA_TASK_CONFIG_ROOT set), and allows anything it cannot read.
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
		if reason := ciguard.CheckCommand(in.ToolInput.Command); reason != "" {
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
