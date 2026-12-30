package main

import (
	"cmp"
	"encoding/json"
	"os"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/multica-ai/multica/server/internal/daemon"
)

// ciWaitHookCmd is the Claude Code and Codex PreToolUse hook installed in task
// settings. It guards Gradle user properties, scans commit/push additions,
// and denies CI waits or whole suites
// only in daemon task runs (MULTICA_TASK_CONFIG_ROOT set). Secret scan errors
// deny recognized commit/push calls with metadata only. It
// matches what the daemon's watchdog matches, so a Bash poll is refused as one
// call here instead of ending the run there.
var ciWaitHookCmd = &cobra.Command{
	Use:    "ci-wait-hook",
	Short:  "Answer a PreToolUse hook in daemon task runs",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		var in struct {
			Cwd       string `json:"cwd"`
			ToolName  string `json:"tool_name"`
			ToolInput struct {
				Command    string `json:"command"`
				Workdir    string `json:"workdir"`
				FilePath   string `json:"file_path"`
				Path       string `json:"path"`
				Pattern    string `json:"pattern"`
				OutputMode string `json:"output_mode"`
			} `json:"tool_input"`
		}
		if strings.TrimSpace(os.Getenv(cli.TaskConfigRootEnv)) == "" || json.NewDecoder(cmd.InOrStdin()).Decode(&in) != nil {
			return nil
		}
		wd, _ := os.Getwd()
		cwd := cmp.Or(in.ToolInput.Workdir, in.Cwd, wd)
		var reason string
		switch in.ToolName {
		case "Read":
			reason = ciguard.CheckGradleFileRead(in.ToolInput.FilePath, cwd, "", "", false)
		case "Grep":
			reason = ciguard.CheckGradleFileRead(in.ToolInput.Path, cwd, in.ToolInput.Pattern, in.ToolInput.OutputMode, true)
		case "Bash":
			command := in.ToolInput.Command
			reason = cmp.Or(ciguard.CheckAppleSim(command, cwd, runtime.GOOS), ciguard.CheckGradleBashRead(command, cwd), ciguard.CheckEnvDump(command),
				ciguard.CheckGitWrites(command, cwd, ciguard.TaskAppScope(os.Getenv, nil)), daemon.PollingCommand(command), ciguard.CheckWholeSuite(command))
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
