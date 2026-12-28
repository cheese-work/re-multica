package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const testRunPresetPolicy = `{"revision":"p1","runtime_id":"rt","servers":{},"required":[],"base":[],` +
	`"tiers":{"balanced":{"revision":"b1","model":"m","effort":"low","servers":{}}}}`

// runPresetServer serves one workspace holding settings and records the
// settings each write sends.
func runPresetServer(t *testing.T, settings string) *[]string {
	t.Helper()
	t.Setenv("MULTICA_TOKEN", "test-token")
	t.Setenv("MULTICA_WORKSPACE_ID", testProjectUUID)
	t.Setenv("MULTICA_AGENT_ID", "")
	t.Setenv("MULTICA_TASK_ID", "")
	var writes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspaces/"+testProjectUUID:
			_, _ = io.WriteString(w, `{"id":"`+testProjectUUID+`","settings":`+settings+`}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/workspaces/"+testProjectUUID:
			var body struct {
				Settings json.RawMessage `json:"settings"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			writes = append(writes, string(body.Settings))
			_, _ = io.WriteString(w, `{"settings":`+string(body.Settings)+`}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MULTICA_SERVER_URL", srv.URL)
	return &writes
}

func runPresetCmd(policyFile string) *cobra.Command {
	cmd := &cobra.Command{}
	cmd.Flags().String("policy-file", policyFile, "")
	return cmd
}

func policyFile(t *testing.T, policy string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func sameJSON(t *testing.T, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("got %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want %q: %v", want, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestWorkspaceRunPresetWritesKeepOtherSettings(t *testing.T) {
	other := `"agent_git_identity_mode":"bot","big":9007199254740993`
	held := `"` + testDefaultUUID + `":{"revision":"keep"}`
	for _, tc := range []struct {
		name, settings, want string
		run                  func() error
	}{
		{"steps on", `{` + other + `}`, `{` + other + `,"run_preset_steps":true}`,
			func() error { return runRunPresetSteps(runPresetCmd(""), []string{"on"}) }},
		{"steps off", `{` + other + `,"run_preset_steps":true,"run_presets":{` + held + `}}`,
			`{` + other + `,"run_presets":{` + held + `}}`,
			func() error { return runRunPresetSteps(runPresetCmd(""), []string{"off"}) }},
		{"set beside another agent", `{` + other + `,"run_presets":{` + held + `}}`,
			`{` + other + `,"run_presets":{` + held + `,"` + testAgentUUID + `":` + testRunPresetPolicy + `}}`,
			func() error {
				return runRunPresetSet(runPresetCmd(policyFile(t, testRunPresetPolicy)), []string{testAgentUUID})
			}},
		{"remove one agent", `{` + other + `,"run_presets":{` + held + `,"` + testAgentUUID + `":{}}}`,
			`{` + other + `,"run_presets":{` + held + `}}`,
			func() error { return runRunPresetRemove(runPresetCmd(""), []string{testAgentUUID}) }},
		{"remove last agent", `{` + other + `,"run_presets":{"` + testAgentUUID + `":{}}}`, `{` + other + `}`,
			func() error { return runRunPresetRemove(runPresetCmd(""), []string{testAgentUUID}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := runPresetServer(t, tc.settings)
			if err := tc.run(); err != nil {
				t.Fatalf("run: %v", err)
			}
			if len(*writes) != 1 {
				t.Fatalf("writes = %v, want one", *writes)
			}
			sameJSON(t, (*writes)[0], tc.want)
			// sameJSON decodes numbers as floats; large integers must survive.
			if !strings.Contains((*writes)[0], "9007199254740993") {
				t.Fatalf("large number changed: %s", (*writes)[0])
			}
		})
	}
}

func TestWorkspaceRunPresetRefusesWithoutWriting(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"unknown field", func() error {
			return runRunPresetSet(runPresetCmd(policyFile(t, `{"revision":"p1","nope":1}`)), []string{testAgentUUID})
		}},
		{"unknown tier", func() error {
			return runRunPresetSet(runPresetCmd(policyFile(t, `{"revision":"p1","tiers":{"turbo":{}}}`)), []string{testAgentUUID})
		}},
		{"no policy file", func() error { return runRunPresetSet(runPresetCmd(""), []string{testAgentUUID}) }},
		{"bad switch", func() error { return runRunPresetSteps(runPresetCmd(""), []string{"yes"}) }},
		{"agent without a policy", func() error { return runRunPresetRemove(runPresetCmd(""), []string{testAgentUUID}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := runPresetServer(t, `{}`)
			if err := tc.run(); err == nil {
				t.Fatal("want an error")
			}
			if len(*writes) != 0 {
				t.Fatalf("writes = %v, want none", *writes)
			}
		})
	}
}

func TestWorkspaceRunPresetGetShowsBothSettings(t *testing.T) {
	runPresetServer(t, `{"agent_git_identity_mode":"bot","run_preset_steps":true,"run_presets":{"a":{}}}`)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = write
	runErr := runRunPresetGet(runPresetCmd(""), nil)
	os.Stdout = stdout
	_ = write.Close()
	out, _ := io.ReadAll(read)
	if runErr != nil {
		t.Fatalf("run: %v", runErr)
	}
	sameJSON(t, string(out), `{"run_preset_steps":true,"run_presets":{"a":{}}}`)
}
