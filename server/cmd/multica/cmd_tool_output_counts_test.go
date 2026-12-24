package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/internal/tooloutput"
)

// The daemon learns from the hook and the reader how much text a run kept out
// of its context, how much came back, and which cut commands ran again.
func TestToolOutputCountsWhatARunSaved(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	t.Setenv(tooloutput.DirEnv, dir)
	run := func(stdin string, args ...string) string {
		t.Helper()
		cmd, _, err := rootCmd.Find(args)
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		cmd.SetIn(strings.NewReader(stdin))
		cmd.SetOut(&out)
		t.Cleanup(func() { cmd.SetIn(nil); cmd.SetOut(nil) })
		if err := cmd.RunE(cmd, args[2:]); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	hook := func(command string, size int) string {
		in, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": command}, "tool_response": strings.Repeat("x", size)})
		cmd := toolSpoolHookCmd
		var out strings.Builder
		cmd.SetIn(strings.NewReader(string(in)))
		cmd.SetOut(&out)
		t.Cleanup(func() { cmd.SetIn(nil); cmd.SetOut(nil) })
		if err := cmd.RunE(cmd, nil); err != nil {
			t.Fatal(err)
		}
		var reply struct {
			Hook struct {
				Output string `json:"updatedToolOutput"`
			} `json:"hookSpecificOutput"`
		}
		_ = json.Unmarshal([]byte(out.String()), &reply)
		return reply.Hook.Output
	}

	first := hook("make a", 20000)
	second := hook("make b", 30000)
	third := hook("make a", 20000)
	hook("make a", 10) // not cut
	_, rest, _ := strings.Cut(first, "tool-output read ")
	handle, _, _ := strings.Cut(rest, " ")
	read := run("", "tool-output", "read", handle)

	want := tooloutput.Counts{Cut: 3, Read: utf8.RuneCountInString(read), Repeated: 1,
		Removed: 70000 - utf8.RuneCountInString(first+second+third)}
	if got := tooloutput.TakeCounts(dir); got != want {
		t.Errorf("counts = %+v, want %+v", got, want)
	}
	if got := tooloutput.TakeCounts(dir); got != (tooloutput.Counts{}) {
		t.Errorf("counts were not cleared: %+v", got)
	}
}
