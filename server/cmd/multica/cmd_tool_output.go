package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/tooloutput"
)

// toolSpoolHookCmd is the PostToolUse hook the daemon installs for Claude Code
// and Antigravity tasks. It replaces large tool output with a bounded preview, only in
// daemon task runs, and leaves anything it cannot read as it is.
var toolSpoolHookCmd = &cobra.Command{
	Use:    "tool-spool-hook",
	Short:  "Answer a PostToolUse hook in daemon task runs",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		var in struct {
			ToolName string          `json:"tool_name"`
			Input    json.RawMessage `json:"tool_input"`
			Response any             `json:"tool_response"`
			// Antigravity's payload has these fields instead.
			ToolCall struct {
				Name string          `json:"name"`
				Args json.RawMessage `json:"args"`
			} `json:"toolCall"`
			Result string `json:"result"`
			Error  string `json:"error"`
		}
		dir := strings.TrimSpace(os.Getenv(tooloutput.DirEnv))
		decoder := json.NewDecoder(cmd.InOrStdin())
		decoder.UseNumber()
		if dir == "" || decoder.Decode(&in) != nil {
			return nil
		}
		if in.ToolCall.Name != "" {
			status := "success"
			if in.Error != "" {
				status = "error"
			} else if in.ToolCall.Name == "run_command" {
				status = "exit code unknown"
			}
			reply := map[string]any{}
			if output, changed := tooloutput.Bound(dir, status, in.Result); changed {
				reply["overwriteResult"] = output
				tooloutput.CountCall(dir, in.ToolCall.Name, in.ToolCall.Args)
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(reply)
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
		tooloutput.CountCall(dir, in.ToolName, in.Input)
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

// useSavedOutput swaps a Bash result's truncated stdout for the output Claude
// Code saved, and drops the pointer to that unredacted file. Above the limit it
// keeps only the start and returns a note about the rest. The end is not kept:
// a secret can begin any distance before it, so only text that is redacted from
// the start on is safe to show.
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
	data, err := io.ReadAll(io.LimitReader(file, maxSavedOutputBytes))
	if err != nil {
		return ""
	}
	text, note := string(data), ""
	if size := info.Size(); size > maxSavedOutputBytes {
		text = trimSplitSecret(text)
		omitted := size - int64(len(text))
		text += fmt.Sprintf("\n[… %d bytes omitted …]", omitted)
		note = fmt.Sprintf("; output truncated, the last %d of %d bytes were not saved", omitted, size)
	}
	fields["stdout"] = text
	delete(fields, "persistedOutputPath")
	delete(fields, "persistedOutputSize")
	return note
}

var (
	privateKeyBlock = regexp.MustCompile(`(?s)-----BEGIN[A-Z\s]*PRIVATE KEY-----.*?(-----END[A-Z\s]*PRIVATE KEY-----|\z)`)
	// Base64 may be wrapped over lines. Any other secret, or the value of an
	// assignment, has no spaces.
	splitValue = regexp.MustCompile(`(?:[A-Za-z0-9+/_-]{20,}(?:\r?\n[A-Za-z0-9+/_-]{4,})*(?:\r?\n?[A-Za-z0-9+/_-]*)?={0,2}|\S+)\z`)
)

// trimSplitSecret drops the end of a cut text that can be the first part of a
// secret. Redaction does not recognize a secret without its other part.
func trimSplitSecret(text string) string {
	if keys := privateKeyBlock.FindAllStringSubmatchIndex(text, -1); len(keys) > 0 {
		if last := keys[len(keys)-1]; last[2] == last[3] { // no END line
			text = text[:last[0]]
		}
	}
	if loc := splitValue.FindStringIndex(text); loc != nil {
		text = text[:loc[0]]
	}
	return text
}

var toolOutputCmd = &cobra.Command{
	Use:    "tool-output",
	Short:  "Read large tool output saved in the current agent session",
	Hidden: true,
}

var toolOutputReadCmd = &cobra.Command{
	Use:   "read <handle>",
	Short: "Print a range of a saved tool output, or the lines that match --grep",
	Args:  exactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		dir := os.Getenv(tooloutput.DirEnv)
		show := func(text string) error {
			tooloutput.CountRead(dir, text)
			_, err := fmt.Fprint(cmd.OutOrStdout(), text)
			return err
		}
		offset, _ := cmd.Flags().GetInt("offset")
		limit, _ := cmd.Flags().GetInt("limit")
		if cmd.Flags().Changed("grep") {
			pattern, _ := cmd.Flags().GetString("grep")
			regex, _ := cmd.Flags().GetBool("regex")
			around, _ := cmd.Flags().GetInt("context")
			text, err := tooloutput.Grep(dir, args[0], pattern, regex, around)
			if err != nil {
				return err
			}
			return show(text)
		}
		text, total, err := tooloutput.Read(dir, args[0], offset, limit)
		if err != nil {
			return err
		}
		if next := max(offset, 0) + utf8.RuneCountInString(text); next < total {
			text += fmt.Sprintf("\n[%d more characters; continue with --offset %d]\n", total-next, next)
		}
		return show(text)
	},
}

func init() {
	toolOutputReadCmd.Flags().Int("offset", 0, "First character to print")
	toolOutputReadCmd.Flags().Int("limit", 4000, fmt.Sprintf("Characters to print, at most %d", tooloutput.MaxReadRunes))
	toolOutputReadCmd.Flags().String("grep", "", "Print the numbered lines that hold this text")
	toolOutputReadCmd.Flags().Bool("regex", false, "Take --grep as a regular expression (RE2)")
	toolOutputReadCmd.Flags().Int("context", 2, fmt.Sprintf("Lines around each match, at most %d", tooloutput.MaxContextLines))
	toolOutputCmd.AddCommand(toolOutputReadCmd)
	rootCmd.AddCommand(toolSpoolHookCmd, toolOutputCmd)
}
