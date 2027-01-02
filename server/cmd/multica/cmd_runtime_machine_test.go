package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// runMachineCommand runs `multica runtime <args>` against replies keyed by
// "METHOD path" and returns stdout and the request bodies. A reply that is a
// string starting with a digit is an error status with its message. An "after
// METHOD path" entry replaces the shutdown state once that request came in.
func runMachineCommand(t *testing.T, replies map[string]string, args ...string) (string, map[string]map[string]any, error) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MULTICA_TASK_ID", "")
	t.Setenv("MULTICA_WORKSPACE_ID", "22222222-2222-2222-2222-222222222222")
	t.Setenv("MULTICA_TOKEN", "test-token")
	got := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		got[key] = body
		if next, ok := replies["after "+key]; ok {
			replies[shutdownPath] = next
		}
		reply, ok := replies[key]
		switch {
		case !ok:
			http.NotFound(w, r)
		case strings.HasPrefix(reply, "403 "):
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": reply[4:]})
		case strings.HasPrefix(reply, "500 "):
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": reply[4:]})
		default:
			_, _ = io.WriteString(w, reply)
		}
	}))
	defer srv.Close()
	t.Setenv("MULTICA_SERVER_URL", srv.URL)

	t.Cleanup(func() {
		reason := runtimePauseCmd.Flags().Lookup("reason")
		_ = reason.Value.Set("")
		reason.Changed = false
		for _, cmd := range []*cobra.Command{runtimePauseCmd, runtimeResumeCmd} {
			request := cmd.Flags().Lookup("request")
			_ = request.Value.Set("")
			request.Changed = false
		}
	})
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = write
	// Flags keep their value between runs of the shared command tree.
	if !strings.Contains(strings.Join(args, " "), "--output") {
		args = append(args, "--output", "table")
	}
	rootCmd.SetArgs(append([]string{"runtime"}, args...))
	runErr := rootCmd.Execute()
	os.Stdout = stdout
	write.Close()
	out, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), got, runErr
}

func TestRuntimePauseAndResumeMachine(t *testing.T) {
	const patch = "PATCH /api/runtimes/rt-1"
	paused := map[string]string{patch: `{"id":"rt-1","daemon_id":"d1","paused_at":"2030-01-01T00:00:00Z"}`}
	running := map[string]string{patch: `{"id":"rt-1","daemon_id":"d1","paused_at":null}`}
	older := map[string]string{patch: `{"id":"rt-1","daemon_id":"d1"}`}

	_, got, err := runMachineCommand(t, paused, "pause", "rt-1")
	if err != nil {
		t.Fatal(err)
	}
	if b := got[patch]; len(b) != 2 || b["paused"] != true || b["apply_to_machine"] != true {
		t.Fatalf("pause body = %v", b)
	}

	out, got, err := runMachineCommand(t, paused, "pause", "rt-1", "--reason", "new disk", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	if b := got[patch]; b["pause_reason"] != "new disk" || !strings.Contains(out, `"paused_at"`) {
		t.Fatalf("pause body = %v, output = %s", b, out)
	}

	if _, got, err = runMachineCommand(t, running, "resume", "rt-1"); err != nil {
		t.Fatal(err)
	}
	if b := got[patch]; len(b) != 2 || b["paused"] != false || b["apply_to_machine"] != true {
		t.Fatalf("resume body = %v", b)
	}

	// A server that ignores the field, or did the opposite, is not a success.
	for _, c := range []struct {
		command string
		replies map[string]string
	}{{"pause", older}, {"resume", older}, {"pause", running}, {"resume", paused}} {
		if _, _, err := runMachineCommand(t, c.replies, c.command, "rt-1"); err == nil {
			t.Errorf("%s read %s as success", c.command, c.replies[patch])
		}
	}

	_, _, err = runMachineCommand(t, map[string]string{patch: "403 you can only edit your own runtimes"}, "pause", "rt-1")
	if msg := cli.FormatError(err, false); !strings.Contains(msg, "you can only edit your own runtimes") {
		t.Fatalf("refusal = %q", msg)
	}
}

const (
	drainPath    = "POST /api/runtimes/rt-1/drain"
	shutdownPath = "GET /api/runtimes/rt-1/shutdown-state"
	drainReply   = `{"runs":[
		{"task_id":"t1","issue_number":7,"issue_title":"Fix\tthe\nlogin","state":"moving","backup_runtime_id":"rt-2"},
		{"task_id":"t2","issue_number":8,"issue_title":"Docs","state":"running","backup_runtime_id":null,"stays_reason":"no_backup"},
		{"task_id":"t3","issue_number":null,"issue_title":null,"state":"running","backup_runtime_id":"rt-3","stays_reason":"brand_new_reason"},
		{"task_id":"t4","issue_number":9,"issue_title":"Old","state":"moved","backup_runtime_id":"rt-3"},
		{"task_id":"t5","issue_number":10,"issue_title":"Race","state":"running","backup_runtime_id":"rt-2"}]}`
)

func TestRuntimeDrainMachine(t *testing.T) {
	replies := map[string]string{
		drainPath:           drainReply,
		shutdownPath:        `{"running":4,"taking_work":false,"elsewhere":true}`,
		"GET /api/runtimes": `[{"id":"rt-2","name":"Claude (box)","custom_name":"Office"}]`,
	}
	out, _, err := runMachineCommand(t, replies, "drain", "rt-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"#7 Fix the login", "Office (rt-2)",
		"finishes here: no backup machine is ready for its agent",
		"finishes here: brand_new_reason",
		"moved    rt-3",
		"finishes here: not moved, run the drain again to retry",
		"Safe to shut down: not yet (runs still on it: 4; another workspace uses it).",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	out, _, err = runMachineCommand(t, replies, "drain", "rt-1", "--output", "json")
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Runs     []map[string]any `json:"runs"`
		Shutdown map[string]any   `json:"shutdown"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil || len(parsed.Runs) != 5 || parsed.Shutdown["safe_to_shut_down"] != false {
		t.Fatalf("json = %s (%v)", out, err)
	}

	replies[drainPath] = `{"runs":[]}`
	replies[shutdownPath] = `{"running":0,"taking_work":false,"elsewhere":false}`
	if out, _, err = runMachineCommand(t, replies, "drain", "rt-1"); err != nil || !strings.Contains(out, "Safe to shut down: yes.") {
		t.Fatalf("empty machine: %v\n%s", err, out)
	}
	replies[shutdownPath] = `{"running":0,"taking_work":true,"elsewhere":false}`
	if out, _, err = runMachineCommand(t, replies, "drain", "rt-1"); err != nil || !strings.Contains(out, "not yet (another runtime on it still takes new runs)") {
		t.Fatalf("machine that takes work: %v\n%s", err, out)
	}
}

func TestRuntimeDrainNeverClaimsMoreThanTheServerSaid(t *testing.T) {
	// An agent run is refused, with the server's reason, and nothing else is asked.
	const refusal = "only a person signed in to Multica can do this, not an agent run or machine token"
	out, got, err := runMachineCommand(t, map[string]string{drainPath: "403 " + refusal}, "drain", "rt-1")
	if msg := cli.FormatError(err, false); !strings.Contains(msg, refusal) || out != "" || len(got) != 1 {
		t.Fatalf("refusal = %q, output = %q, requests = %v", msg, out, got)
	}

	// The drain worked but the check did not: show the runs, then fail.
	for _, state := range []string{"500 boom", `{"running":0}`, `{}`} {
		out, _, err := runMachineCommand(t, map[string]string{drainPath: drainReply, shutdownPath: state}, "drain", "rt-1")
		if err == nil || !strings.Contains(err.Error(), "the machine is drained, but") {
			t.Errorf("shutdown-state %s: err = %v", state, err)
		}
		if !strings.Contains(out, "t1") || strings.Contains(out, "Safe to shut down") {
			t.Errorf("shutdown-state %s: output = %s", state, out)
		}
	}

	for _, reply := range []string{"{}", `{"runs":null}`, "500 failed to pause the machine"} {
		if out, _, err := runMachineCommand(t, map[string]string{drainPath: reply}, "drain", "rt-1"); err == nil || out != "" {
			t.Errorf("drain reply %s: err = %v, output = %q", reply, err, out)
		}
	}
}

func TestRuntimeDrainVerdictIsNotOlderThanTheTable(t *testing.T) {
	out, _, err := runMachineCommand(t, map[string]string{
		drainPath:                 drainReply,
		shutdownPath:              `{"running":0,"taking_work":false,"elsewhere":false}`,
		"GET /api/runtimes":       `[]`,
		"after GET /api/runtimes": `{"running":0,"taking_work":true,"elsewhere":false}`,
	}, "drain", "rt-1")
	if err != nil || strings.Contains(out, "Safe to shut down: yes") || !strings.Contains(out, "still takes new runs") {
		t.Fatalf("machine resumed during the names lookup: %v\n%s", err, out)
	}
}

func TestRuntimeDrainTableHasOnlyPrintableText(t *testing.T) {
	out, _, err := runMachineCommand(t, map[string]string{
		drainPath: `{"runs":[{"task_id":"t1","issue_number":7,"issue_title":"Sửa\u001b[8m\u009b2J\u202e\r\nlogin","state":"mov\u0007ing\u0008","backup_runtime_id":"rt-2"},
			{"task_id":"t2","state":"running","stays_reason":"new\u001breason"}]}`,
		"GET /api/runtimes": `[{"id":"rt-2","name":"Off\u001b[1Aice"}]`,
		shutdownPath:        `{"running":1,"taking_work":false,"elsewhere":false}`,
	}, "drain", "rt-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range out {
		if r != '\n' && !unicode.IsPrint(r) {
			t.Errorf("output has %U:\n%q", r, out)
		}
	}
	if lines := strings.Split(strings.TrimSpace(out), "\n"); len(lines) != 4 || !strings.Contains(lines[1], "#7 Sửa[8m2J login") || !strings.HasPrefix(lines[3], "Safe to shut down: not yet") {
		t.Errorf("output = %q", out)
	}
}

func TestRuntimePauseRequestKeepsExactReason(t *testing.T) {
	const post = "POST /api/workspaces/22222222-2222-2222-2222-222222222222/machine-pause-proposals"
	const reason = "  Replace disk — keep queued work  "
	_, got, err := runMachineCommand(t, map[string]string{post: `{"id":"proposal-1"}`},
		"pause", "rt-1", "--request", "Scheduled maintenance", "--reason", reason)
	if err != nil {
		t.Fatal(err)
	}
	if body := got[post]; len(got) != 1 || body["paused"] != true || body["runtime_id"] != "rt-1" ||
		body["pause_reason"] != reason || body["reason"] != "Scheduled maintenance" {
		t.Fatalf("request = %v", got)
	}
}
