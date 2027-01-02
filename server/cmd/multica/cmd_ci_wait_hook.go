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

// ciWaitHookCmd answers pre-tool hooks in daemon task runs
// (MULTICA_TASK_CONFIG_ROOT set). It guards Gradle user properties, scans
// commit and push additions, and denies CI waits or whole suites. Secret scan
// failures refuse recognized commit and push calls with metadata only.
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
				Command          string   `json:"command"`
				Chars            string   `json:"chars"`
				Workdir          string   `json:"workdir"`
				FilePath         string   `json:"file_path"`
				OpenCodeFilePath string   `json:"filePath"`
				Path             string   `json:"path"`
				Paths            []string `json:"paths"`
				Pattern          string   `json:"pattern"`
				OutputMode       string   `json:"output_mode"`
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
		case "read", "read_file":
			reason = ciguard.CheckGradleFileRead(cmp.Or(in.ToolInput.OpenCodeFilePath, in.ToolInput.Path), cwd, "", "", false)
		case "grep":
			reason = ciguard.CheckGradleFileRead(in.ToolInput.Path, cwd, "", "", true)
		case "search":
			paths := in.ToolInput.Paths
			if len(paths) == 0 {
				paths = []string{""}
			}
			for _, path := range paths {
				if reason = ciguard.CheckGradleFileRead(path, cwd, "", "", true); reason != "" {
					break
				}
			}
		case "bash", "monitor":
			reason = ciguard.CheckGradleBashRead(in.ToolInput.Command, cwd)
		case "bash_input":
			reason = ciguard.CheckGradleBashRead(in.ToolInput.Chars, cwd)
		case "Grep":
			reason = ciguard.CheckGradleFileRead(in.ToolInput.Path, cwd, in.ToolInput.Pattern, in.ToolInput.OutputMode, true)
		case "Bash":
			command := in.ToolInput.Command
			reason = cmp.Or(ciguard.CheckAppleSim(command, cwd, runtime.GOOS), ciguard.CheckGradleBashRead(command, cwd), ciguard.CheckEnvDump(command),
				ciguard.CheckGitWrites(command, cwd, ciguard.TaskAppScope(os.Getenv)), daemon.PollingCommand(command), ciguard.CheckWholeSuite(command))
			if reason == "" {
				reason = ciguard.CheckGitHubText(command, cwd)
			}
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
