package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/tooloutput"
)

func runToolSpoolHook(t *testing.T, stdin string) string {
	t.Helper()
	var out bytes.Buffer
	toolSpoolHookCmd.SetIn(strings.NewReader(stdin))
	toolSpoolHookCmd.SetOut(&out)
	t.Cleanup(func() { toolSpoolHookCmd.SetIn(nil); toolSpoolHookCmd.SetOut(nil) })
	if err := toolSpoolHookCmd.RunE(toolSpoolHookCmd, nil); err != nil {
		t.Fatalf("hook failed: %v", err)
	}
	return out.String()
}

func runToolOutputRead(t *testing.T, handle string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	toolOutputReadCmd.SetOut(&out)
	t.Cleanup(func() { toolOutputReadCmd.SetOut(nil) })
	err := toolOutputReadCmd.RunE(toolOutputReadCmd, []string{handle})
	return out.String(), err
}

func TestToolSpoolHookReplacesLongOutput(t *testing.T) {
	const token = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	stdin, err := json.Marshal(map[string]any{
		"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": "cat build.log"},
		"tool_response": map[string]any{"stdout": "begin " + token + " " + strings.Repeat("x", 20000) + " end", "stderr": "", "interrupted": false, "isImage": false},
	})
	if err != nil {
		t.Fatal(err)
	}

	// An interactive session has no spool directory: the hook stays out.
	t.Setenv(tooloutput.DirEnv, "")
	if out := runToolSpoolHook(t, string(stdin)); out != "" {
		t.Fatalf("hook answered %q outside a task", out)
	}

	dir := filepath.Join(t.TempDir(), "tool-output")
	t.Setenv(tooloutput.DirEnv, dir)
	var reply struct {
		Hook struct {
			Event  string `json:"hookEventName"`
			Output struct {
				Stdout      string `json:"stdout"`
				Stderr      string `json:"stderr"`
				Interrupted *bool  `json:"interrupted"`
				IsImage     *bool  `json:"isImage"`
			} `json:"updatedToolOutput"`
		} `json:"hookSpecificOutput"`
	}
	out := runToolSpoolHook(t, string(stdin))
	if err := json.Unmarshal([]byte(out), &reply); err != nil || reply.Hook.Event != "PostToolUse" {
		t.Fatalf("hook answered %q: %v", out, err)
	}
	got := reply.Hook.Output
	if got.Interrupted == nil || got.IsImage == nil {
		t.Fatalf("the Bash output shape was not kept: %s", out)
	}
	if strings.Contains(out, token) || len(got.Stdout) > 3600 || !strings.Contains(got.Stdout, "Status: exit code unknown") {
		t.Fatalf("stdout = %q", got.Stdout)
	}

	_, rest, ok := strings.Cut(got.Stdout, "tool-output read ")
	if !ok {
		t.Fatalf("no read handle in %q", got.Stdout)
	}
	handle, _, _ := strings.Cut(rest, " ")
	text, err := runToolOutputRead(t, handle)
	if err != nil || !strings.HasPrefix(text, "begin [REDACTED GITHUB TOKEN] xxx") || !strings.Contains(text, "more characters") {
		t.Fatalf("read = %.80q, %v", text, err)
	}

	// Another task's directory does not hold the handle.
	t.Setenv(tooloutput.DirEnv, filepath.Join(t.TempDir(), "tool-output"))
	if text, err := runToolOutputRead(t, handle); err == nil {
		t.Fatalf("another task read %.80q", text)
	}

	for _, ignored := range []string{`not json`, `{"tool_name":"Bash","tool_response":{"stdout":"short"}}`} {
		if out := runToolSpoolHook(t, ignored); out != "" {
			t.Fatalf("hook answered %q for %s", out, ignored)
		}
	}
}

// Above its own limit Claude Code hands the hook only the head of the output
// and saves the rest to a file. The spool takes the whole file, and the reply
// drops the pointer to that unredacted copy.
func TestToolSpoolHookReadsPersistedBashOutput(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tool-output")
	t.Setenv(tooloutput.DirEnv, dir)
	saved := filepath.Join(t.TempDir(), "saved.txt")
	full := strings.Repeat("x", 50000) + " the real end"
	if err := os.WriteFile(saved, []byte(full), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, err := json.Marshal(map[string]any{"tool_name": "Bash", "tool_response": map[string]any{
		"stdout": full[:30000], "stderr": "", "persistedOutputPath": saved, "persistedOutputSize": len(full),
	}})
	if err != nil {
		t.Fatal(err)
	}
	out := runToolSpoolHook(t, string(stdin))
	if !strings.Contains(out, "the real end") || strings.Contains(out, "persistedOutput") || len(out) > 4000 {
		t.Fatalf("hook answered %d bytes: %.200q", len(out), out)
	}
}

// A log above the save limit keeps its real end, says what is missing, and is
// never cut inside a secret.
func TestToolSpoolHookReportsTruncatedSavedOutput(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tool-output")
	t.Setenv(tooloutput.DirEnv, dir)
	const limit, guard = 256 << 10, 16 << 10
	previous := maxSavedOutputBytes
	maxSavedOutputBytes = limit
	t.Cleanup(func() { maxSavedOutputBytes = previous })

	key := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat("MIIEkeybody0123456789abcdef\n", 60) + "-----END RSA PRIVATE KEY-----\n"
	full := []byte(strings.Repeat("0123456789abcde\n", 3*limit/16))
	// One key lies across each planned cut.
	copy(full[limit/2-guard-len(key)/2:], key)
	copy(full[len(full)-limit/2+guard-len(key)/2:], key)
	full = append(full, "the real end"...)
	saved := filepath.Join(t.TempDir(), "saved.txt")
	if err := os.WriteFile(saved, full, 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, err := json.Marshal(map[string]any{"tool_name": "Bash", "tool_response": map[string]any{
		"stdout": "head", "stderr": "", "persistedOutputPath": saved, "persistedOutputSize": len(full),
	}})
	if err != nil {
		t.Fatal(err)
	}
	out := runToolSpoolHook(t, string(stdin))
	if !strings.Contains(out, "the real end") || !strings.Contains(out, fmt.Sprintf("of %d bytes were not saved", len(full))) {
		t.Fatalf("hook answered %.400q", out)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("spool files = %v, %v", files, err)
	}
	text, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if len(text) > limit || len(text) < limit*3/4 || strings.Contains(string(text), "keybody") || !strings.Contains(string(text), "bytes omitted") {
		t.Fatalf("spooled %d bytes, key leaked %v", len(text), strings.Contains(string(text), "keybody"))
	}
}

func TestToolSpoolHookReportsExitStatus(t *testing.T) {
	t.Setenv(tooloutput.DirEnv, filepath.Join(t.TempDir(), "tool-output"))
	long := strings.Repeat("x", 20000)
	for name, tc := range map[string]struct{ stdin, want string }{
		"numeric code":    {`{"tool_name":"Bash","tool_response":{"stdout":"` + long + `","exitCode":1}}`, "Status: exit code 1."},
		"no code":         {`{"tool_name":"Bash","tool_response":{"stdout":"` + long + `"}}`, "Status: exit code unknown."},
		"interrupted":     {`{"tool_name":"Bash","tool_response":{"stdout":"` + long + `","interrupted":true}}`, "Status: interrupted."},
		"background task": {`{"tool_name":"TaskOutput","tool_response":{"task":{"status":"failed","output":"` + long + `","exitCode":2}}}`, "Status: exit code 2."},
		"running task":    {`{"tool_name":"TaskOutput","tool_response":{"task":{"status":"running","output":"` + long + `","exitCode":null}}}`, "Status: exit code unknown."},
		"other tool":      {`{"tool_name":"WebFetch","tool_response":{"result":"` + long + `","code":200}}`, "Status: success."},
	} {
		if out := runToolSpoolHook(t, tc.stdin); !strings.Contains(out, tc.want) {
			t.Errorf("%s: %.200q lacks %q", name, out, tc.want)
		}
	}
}
