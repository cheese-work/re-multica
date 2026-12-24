package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/tooloutput"
)

// toolSpoolHookCmd is the Claude Code PostToolUse hook the daemon installs in
// task settings. It replaces large tool output with a bounded preview, only in
// daemon task runs, and leaves anything it cannot read as it is.
var toolSpoolHookCmd = &cobra.Command{
	Use:    "tool-spool-hook",
	Short:  "Answer a Claude Code PostToolUse hook in daemon task runs",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		var in struct {
			ToolName string `json:"tool_name"`
			Response any    `json:"tool_response"`
		}
		dir := strings.TrimSpace(os.Getenv(tooloutput.DirEnv))
		decoder := json.NewDecoder(cmd.InOrStdin())
		decoder.UseNumber()
		if dir == "" || decoder.Decode(&in) != nil {
			return nil
		}
		status := toolStatus(in.ToolName, in.Response)
		// Only Claude Code writes these Bash fields; a command's output cannot.
		if fields, ok := in.Response.(map[string]any); ok && in.ToolName == "Bash" {
			if path, ok := fields["persistedOutputPath"].(string); ok {
				useSavedOutput(fields, path)
			}
		}
		output, changed := tooloutput.Bound(dir, status, in.Response)
		if !changed {
			return nil
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "PostToolUse", "updatedToolOutput": output,
		}})
	},
}

// toolStatus names how the tool call ended. A command's exit code is unknown
// unless the response carries it.
func toolStatus(tool string, response any) string {
	fields, _ := response.(map[string]any)
	task, _ := fields["task"].(map[string]any)
	if fields["interrupted"] == true {
		return "interrupted"
	}
	for _, value := range []any{fields["exitCode"], fields["exit_code"], task["exitCode"]} {
		if code, ok := value.(json.Number); ok {
			return "exit code " + code.String()
		}
	}
	if fields["isError"] == true || fields["is_error"] == true {
		return "error"
	}
	if tool == "Bash" || tool == "TaskOutput" {
		return "exit code unknown"
	}
	return "success"
}

// maxSavedOutputBytes bounds how much of Claude Code's saved output is spooled.
const maxSavedOutputBytes = 16 << 20

// useSavedOutput swaps a Bash result's truncated stdout for the full output
// Claude Code saved, and drops the pointer to that unredacted file.
func useSavedOutput(fields map[string]any, path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSavedOutputBytes))
	if err != nil {
		return
	}
	fields["stdout"] = string(data)
	delete(fields, "persistedOutputPath")
	delete(fields, "persistedOutputSize")
}

var toolOutputCmd = &cobra.Command{
	Use:    "tool-output",
	Short:  "Read large tool output saved by the current task",
	Hidden: true,
}

var toolOutputReadCmd = &cobra.Command{
	Use:   "read <handle>",
	Short: "Print a range of a saved tool output",
	Args:  exactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		offset, _ := cmd.Flags().GetInt("offset")
		limit, _ := cmd.Flags().GetInt("limit")
		text, total, err := tooloutput.Read(os.Getenv(tooloutput.DirEnv), args[0], offset, limit)
		if err != nil {
			return err
		}
		fmt.Fprint(cmd.OutOrStdout(), text)
		if next := max(offset, 0) + utf8.RuneCountInString(text); next < total {
			fmt.Fprintf(cmd.OutOrStdout(), "\n[%d more characters; continue with --offset %d]\n", total-next, next)
		}
		return nil
	},
}

func init() {
	toolOutputReadCmd.Flags().Int("offset", 0, "First character to print")
	toolOutputReadCmd.Flags().Int("limit", 4000, fmt.Sprintf("Characters to print, at most %d", tooloutput.MaxReadRunes))
	toolOutputCmd.AddCommand(toolOutputReadCmd)
	rootCmd.AddCommand(toolSpoolHookCmd, toolOutputCmd)
}
