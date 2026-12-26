package main

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const (
	actionUUID  = "11111111-1111-1111-1111-111111111111"
	actionUUID2 = "22222222-2222-2222-2222-222222222222"
)

// runNamedAction runs one command of the group and returns the writes it sent.
func runNamedAction(t *testing.T, register func(*cobra.Command), stdin string, args ...string) ([]string, error) {
	t.Helper()
	var writes []string
	apiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			switch {
			case strings.HasSuffix(r.URL.Path, "/restart"):
				io.WriteString(w, `{"instance":{"id":"boot"},"operation":{"id":"last"}}`)
			case strings.HasSuffix(r.URL.Path, "/members"):
				io.WriteString(w, `[{"id":"m1","user_id":"`+actionUUID2+`","name":"Ada"}]`)
			case r.URL.Path == "/api/agents":
				io.WriteString(w, `[{"id":"`+actionUUID+`","name":"Bot"}]`)
			default:
				writes = append(writes, "GET "+r.URL.Path)
				io.WriteString(w, `{}`)
			}
			return
		}
		body, _ := io.ReadAll(r.Body)
		writes = append(writes, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(body)))
		w.WriteHeader(http.StatusNoContent)
	})
	root := &cobra.Command{Use: "root", SilenceUsage: true, SilenceErrors: true}
	register(root)
	root.SetArgs(args)
	root.SetIn(strings.NewReader(stdin))
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	err := root.Execute()
	return writes, err
}

type namedActionCase struct {
	args   []string
	want   string
	remove bool
}

func checkNamedActions(t *testing.T, register func(*cobra.Command), cases []namedActionCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(strings.Join(tc.args[:1], " "), func(t *testing.T) {
			args := tc.args
			if tc.remove {
				for _, answer := range []string{"", "n\n"} {
					if writes, err := runNamedAction(t, register, answer, args...); err == nil || len(writes) != 0 {
						t.Fatalf("%v answered %q: err = %v, sent %v; want a refusal and no request", args, answer, err, writes)
					}
				}
				args = append(args, "--yes")
			}
			writes, err := runNamedAction(t, register, "", args...)
			if err != nil || len(writes) != 1 || writes[0] != tc.want {
				t.Fatalf("%v: err = %v, sent %q, want %q", args, err, writes, tc.want)
			}
		})
	}
}

func TestRuntimeActions(t *testing.T) {
	checkNamedActions(t, addRuntimeActions, []namedActionCase{
		{args: []string{"restart", "r1"}, want: `POST /api/runtimes/r1/restart {"instance_id":"boot","previous_id":"last"}`},
		{args: []string{"cancel-restart", "r1", "x1"}, want: "POST /api/runtimes/r1/restart/x1/cancel"},
		{args: []string{"cancel-update", "r1", "u1"}, want: "POST /api/runtimes/r1/update/u1/cancel"},
		{args: []string{"rate-limits"}, want: "GET /api/runtimes/rate-limits"},
		{args: []string{"rate-limits", "r1"}, want: "GET /api/runtimes/r1/rate-limits"},
	})
}

func TestAgentActions(t *testing.T) {
	register := func(root *cobra.Command) {
		skills := &cobra.Command{Use: "skills"}
		root.AddCommand(skills)
		addAgentActions(root, skills)
	}
	checkNamedActions(t, register, []namedActionCase{
		{args: []string{"runtime-order", "get", "a1"}, want: "GET /api/agents/a1/runtime-order"},
		{args: []string{"runtime-order", "set", "a1", "--runtime-ids", "r1,r2"}, want: `PUT /api/agents/a1/runtime-order {"entries":[{"keep_settings":true,"runtime_id":"r1"},{"keep_settings":true,"runtime_id":"r2"}]}`},
		{args: []string{"runtime-order", "set", "a1", "--clear"}, want: `PUT /api/agents/a1/runtime-order {"entries":[]}`, remove: true},
		{args: []string{"cancel-tasks", "a1"}, want: "POST /api/agents/a1/cancel-tasks", remove: true},
		{args: []string{"skills", "enable", "a1", "s1"}, want: `PUT /api/agents/a1/skills/s1/enabled {"enabled":true}`},
		{args: []string{"skills", "disable", "a1", "s1"}, want: `PUT /api/agents/a1/skills/s1/enabled {"enabled":false}`},
	})
}

func TestAutopilotActions(t *testing.T) {
	base := "/api/autopilots/" + actionUUID
	checkNamedActions(t, addAutopilotActions, []namedActionCase{
		{args: []string{"replay-delivery", actionUUID, "d1"}, want: "POST " + base + "/deliveries/d1/replay"},
		{args: []string{"run-get", actionUUID, "n1"}, want: "GET " + base + "/runs/n1"},
		{args: []string{"collaborator-add", actionUUID, "Ada"}, want: "POST " + base + `/collaborators {"user_id":"` + actionUUID2 + `"}`},
		{args: []string{"collaborator-remove", actionUUID, "Ada"}, want: "DELETE " + base + "/collaborators/" + actionUUID2, remove: true},
	})
}

func TestRuntimeOrderSetNeverClearsByAccident(t *testing.T) {
	for _, flags := range [][]string{
		{}, {"--runtime-ids", ""}, {"--runtime-ids", ","}, {"--runtime-ids", "r1,"}, {"--runtime-ids", " "},
		{"--runtime-ids", "r1", "--clear"},
	} {
		register := func(root *cobra.Command) { addAgentActions(root, &cobra.Command{Use: "skills"}) }
		writes, err := runNamedAction(t, register, "", append([]string{"runtime-order", "set", "a1", "--yes"}, flags...)...)
		if err == nil || len(writes) != 0 {
			t.Errorf("%q: err = %v, sent %q", flags, err, writes)
		}
	}
}
