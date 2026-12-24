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
	"github.com/multica-ai/multica/server/pkg/redact"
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
				status += useSavedOutput(fields, path)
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

// maxSavedOutputBytes bounds how much of Claude Code's saved output is
// spooled: redaction takes about a second per MiB, and the agent waits for it.
var maxSavedOutputBytes int64 = 16 << 20

// cutGuardBytes is how far a cut may move to keep a secret whole. It exceeds
// the longest secret that spans lines, a private key.
const cutGuardBytes = 16 << 10

// useSavedOutput swaps a Bash result's truncated stdout for the output Claude
// Code saved, and drops the pointer to that unredacted file. Above the limit it
// keeps both ends and returns a note about the missing middle.
func useSavedOutput(fields map[string]any, path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return ""
	}
	read := func(from, to int64) string {
		data, readErr := io.ReadAll(io.NewSectionReader(file, from, to-from))
		if readErr != nil {
			err = readErr
		}
		return string(data)
	}
	size, text, note := info.Size(), "", ""
	if size <= maxSavedOutputBytes {
		text = read(0, size)
	} else {
		keep := maxSavedOutputBytes/2 - cutGuardBytes
		head, tail := read(0, keep+cutGuardBytes), read(size-keep-cutGuardBytes, size)
		head, tail = head[:secretFreeCut(head, int(keep))], tail[secretFreeCut(tail, cutGuardBytes):]
		omitted := size - int64(len(head)+len(tail))
		text = fmt.Sprintf("%s\n[… %d bytes omitted …]\n%s", head, omitted, tail)
		note = fmt.Sprintf("; output truncated, %d middle bytes of %d bytes were not saved", omitted, size)
	}
	if err != nil {
		return ""
	}
	fields["stdout"] = text
	delete(fields, "persistedOutputPath")
	delete(fields, "persistedOutputSize")
	return note
}

// secretFreeCut returns the last offset at or up to cutGuardBytes before at
// that no secret spans: redacting both sides alone then equals redacting them
// together. A secret cut in two would escape redaction.
func secretFreeCut(text string, at int) int {
	at = min(at, len(text))
	low := max(at-cutGuardBytes, 0)
	window := text[low:min(at+cutGuardBytes, len(text))]
	whole := redact.Text(window)
	for cut := at - low; cut > 0; cut -= 1 << 10 {
		for cut > 0 && cut < len(window) && !utf8.RuneStart(window[cut]) {
			cut--
		}
		if redact.Text(window[:cut])+redact.Text(window[cut:]) == whole {
			return low + cut
		}
	}
	return low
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
