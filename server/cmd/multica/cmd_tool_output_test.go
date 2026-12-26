package main

import (
	"bytes"
	"encoding/base64"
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

// Only the start of a log above the save limit is spooled, and the notice says
// what is missing. No part of a secret that a cut splits is kept, however long
// it is or how many lines it spans.
func TestToolSpoolHookTruncatesSavedOutputWithoutSplittingSecrets(t *testing.T) {
	// Keep room for the 40 KiB secret and 34 KiB assignment prefix below.
	// More filler only adds redaction work, especially under the race detector.
	const limit = 128 << 10
	previous := maxSavedOutputBytes
	maxSavedOutputBytes = limit
	t.Cleanup(func() { maxSavedOutputBytes = previous })

	// Distinct text, so that any kept piece of it is recognized.
	unique := func(n int) string {
		var b strings.Builder
		for i := 0; b.Len() < n; i++ {
			fmt.Fprintf(&b, "Zq%dx", i)
		}
		return b.String()
	}
	wrap := func(text string) string {
		var b strings.Builder
		for len(text) > 76 {
			b.WriteString(text[:76] + "\n")
			text = text[76:]
		}
		return b.String() + text
	}
	key := func(n int) string {
		return "-----BEGIN RSA PRIVATE KEY-----\n" + wrap(unique(n)) + "\n-----END RSA PRIVATE KEY-----"
	}
	for name, tc := range map[string]struct{ before, secret, after string }{
		"spaces before a password":    {"PASSWORD=" + strings.Repeat(" ", 17<<10), unique(2000), "\n"},
		"lines before a password":     {"PASSWORD=" + strings.Repeat("\n", 17<<10), unique(2000), "\n"},
		"assignment over three words": {"PASSWORD" + strings.Repeat(" ", 17<<10) + "=" + strings.Repeat("\n", 17<<10), unique(2000), "\n"},
		"private key":                 {"", key(1600), "\n"},
		"private key over 16 KiB":     {"", key(40 << 10), "\n"},
		"connection string":           {"postgres://user:", unique(20 << 10), "@db/app\n"},
		"wrapped base64":              {"", wrap(base64.StdEncoding.EncodeToString([]byte(key(1600)))), "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "tool-output")
			t.Setenv(tooloutput.DirEnv, dir)
			full := []byte(strings.Repeat("0123456 89abcde\n", 4*limit/16))
			// The secret lies across the cut at the limit, and across the
			// points a kept tail of this size could start at.
			for _, cut := range []int{limit, len(full) - limit/2 + 16<<10} {
				copy(full[cut-len(tc.secret)/2-len(tc.before):], tc.before+tc.secret+tc.after)
			}
			full = append(full, "the end"...)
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
			if !strings.Contains(out, fmt.Sprintf("of %d bytes were not saved", len(full))) || strings.Contains(out, "persistedOutput") {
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
			if len(text) > limit+200 || len(text) < limit/2 || !strings.Contains(string(text), "bytes omitted") {
				t.Fatalf("spooled %d bytes ending in %.80q", len(text), text[len(text)-80:])
			}
			for i := 0; i+16 <= len(tc.secret); i += 8 {
				if piece := tc.secret[i : i+16]; !strings.Contains(piece, "PRIVATE") && !strings.Contains(piece, "---") && bytes.Contains(text, []byte(piece)) {
					t.Fatalf("spool holds %q, byte %d of the %d byte secret", piece, i, len(tc.secret))
				}
			}
		})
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

// agy hands its hooks the text of a result and takes a replacement text back.
// It expects a JSON object even when nothing changes.
func TestToolSpoolHookAnswersAntigravity(t *testing.T) {
	const token = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	t.Setenv(tooloutput.DirEnv, filepath.Join(t.TempDir(), "tool-output"))
	payload := func(fields map[string]any) string {
		fields["conversationId"], fields["stepIdx"], fields["hookEventName"] = "c1", 3, "PostToolUse"
		fields["toolCall"] = map[string]any{"id": "t1", "name": "run_command", "args": map[string]any{"CommandLine": "make"}}
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	long := token + " " + strings.Repeat("x", 20000) + "THE END"
	for name, tc := range map[string]struct {
		fields map[string]any
		status string
	}{
		"finished": {map[string]any{"result": long, "error": ""}, "Status: exit code unknown."},
		"failed":   {map[string]any{"result": long, "error": "exit status 2"}, "Status: error."},
	} {
		out := runToolSpoolHook(t, payload(tc.fields))
		var reply map[string]string
		if err := json.Unmarshal([]byte(out), &reply); err != nil || len(reply) != 1 {
			t.Fatalf("%s: hook answered %.300q, %v", name, out, err)
		}
		text := reply["overwriteResult"]
		if len(text) > 3600 || strings.Contains(text, token) || !strings.Contains(text, tc.status) || !strings.HasSuffix(text, "THE END") {
			t.Errorf("%s: overwriteResult = %.300q", name, text)
		}
	}
	// A short result, and a CLI that sends no result, are left alone.
	for _, fields := range []map[string]any{{"result": "short"}, {}} {
		if out := runToolSpoolHook(t, payload(fields)); strings.TrimSpace(out) != "{}" {
			t.Errorf("hook answered %q for %v", out, fields)
		}
	}
	t.Setenv(tooloutput.DirEnv, "")
	if out := runToolSpoolHook(t, payload(map[string]any{"result": long})); out != "" {
		t.Errorf("hook answered %q outside a task", out)
	}
}

func TestToolOutputReadGrepFlags(t *testing.T) {
	t.Setenv(tooloutput.DirEnv, filepath.Join(t.TempDir(), "tool-output"))
	stdin, err := json.Marshal(map[string]any{"tool_name": "Bash", "tool_response": map[string]any{
		"stdout": strings.Repeat("filler line\n", 1000) + "FAIL: a.b\n" + strings.Repeat("filler line\n", 1000),
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(runToolSpoolHook(t, string(stdin)), "tool-output read ")
	handle, _, _ := strings.Cut(rest, " ")
	for name, tc := range map[string]struct {
		flags map[string]string
		want  string
	}{
		"literal": {map[string]string{"grep": "a.b", "context": "1"}, "[1 of 2001 lines match]\n1000-filler line\n1001:FAIL: a.b\n1002-filler line\n"},
		"regex":   {map[string]string{"grep": "^FAIL", "regex": "true", "context": "0"}, "[1 of 2001 lines match]\n1001:FAIL: a.b\n"},
	} {
		for flag, value := range tc.flags {
			if err := toolOutputReadCmd.Flags().Set(flag, value); err != nil {
				t.Fatal(err)
			}
		}
		got, err := runToolOutputRead(t, handle)
		for flag := range tc.flags {
			f := toolOutputReadCmd.Flags().Lookup(flag)
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		}
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}
