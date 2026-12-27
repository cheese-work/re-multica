package main

import (
	"bytes"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestIssueActions(t *testing.T) {
	issue := "/api/issues/" + actionUUID
	for name, tc := range map[string]struct {
		args []string
		want []string
	}{
		"read":    {[]string{"read", actionUUID}, []string{"POST " + issue + "/read"}},
		"unread":  {[]string{"unread", actionUUID}, []string{"POST " + issue + "/unread"}},
		"env":     {[]string{"environment", "list", actionUUID}, []string{"GET " + issue + "/environments"}},
		"restart": {[]string{"environment", "restart", actionUUID, "e1"}, []string{"POST " + issue + "/environments/e1/restart"}},
		"usage":   {[]string{"task-usage", actionUUID2}, []string{"GET /api/tasks/" + actionUUID2 + "/usage"}},
		"reassign": {[]string{"reassign-task", actionUUID2, "--to", "Bot"},
			[]string{"POST /api/tasks/" + actionUUID2 + `/reassign {"agent_id":"` + actionUUID + `"}`}},
	} {
		t.Run(name, func(t *testing.T) {
			writes, err := runNamedAction(t, addIssueActions, "", tc.args...)
			if err != nil || !slices.Equal(writes, tc.want) {
				t.Fatalf("err = %v, sent %q, want %q", err, writes, tc.want)
			}
		})
	}
}

func TestIssueEnvironmentLogsWaitsForTheMachine(t *testing.T) {
	old := environmentLogPoll
	environmentLogPoll = time.Millisecond
	t.Cleanup(func() { environmentLogPoll = old })
	polls := 0
	apiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			io.WriteString(w, `{"id":"c1","status":"pending"}`)
		case r.URL.Path == "/api/issues/"+actionUUID+"/environment-commands/c1":
			if polls++; polls < 2 {
				io.WriteString(w, `{"id":"c1","status":"pending"}`)
				return
			}
			io.WriteString(w, `{"id":"c1","status":"succeeded","output":"line\n"}`)
		default:
			io.WriteString(w, `{"id":"`+actionUUID+`"}`)
		}
	})
	root := &cobra.Command{Use: "root"}
	addIssueActions(root)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"environment", "logs", actionUUID, "e1"})
	if err := root.Execute(); err != nil || out.String() != "line\n" {
		t.Fatalf("err = %v, output %q", err, out.String())
	}
}

func TestWorkspaceActions(t *testing.T) {
	register := func(root *cobra.Command) {
		member := &cobra.Command{Use: "member"}
		root.AddCommand(member)
		addWorkspaceActions(root, member)
	}
	base := "/api/workspaces/" + actionUUID
	checkNamedActions(t, register, []namedActionCase{
		{args: []string{"invitation", "list", actionUUID}, want: "GET " + base + "/invitations"},
		{args: []string{"invitation", "revoke", "i1", actionUUID}, want: "DELETE " + base + "/invitations/i1", remove: true},
		{args: []string{"member", "set-role", "Ada", "admin", actionUUID}, want: "PATCH " + base + `/members/m1 {"role":"admin"}`},
		{args: []string{"member", "remove", "Ada", actionUUID}, want: "DELETE " + base + "/members/m1", remove: true},
		{args: []string{"plugin", "list", actionUUID}, want: "GET " + base + "/plugins"},
		{args: []string{"plugin", "enable", "p1", actionUUID}, want: "POST " + base + "/plugins/p1/enable"},
		{args: []string{"plugin", "disable", "p1", actionUUID}, want: "POST " + base + "/plugins/p1/disable"},
	})
}

func TestDocAndSkillActions(t *testing.T) {
	register := func(root *cobra.Command) {
		comment := &cobra.Command{Use: "comment"}
		root.AddCommand(comment)
		addDocSkillActions(root, comment, root)
	}
	doc := "/api/docs/" + actionUUID
	checkNamedActions(t, register, []namedActionCase{
		{args: []string{"delete", actionUUID}, want: "DELETE " + doc, remove: true},
		{args: []string{"comment", "resolve", actionUUID, "c1"}, want: "POST " + doc + "/comments/c1/resolve"},
		{args: []string{"comment", "reopen", actionUUID, "c1"}, want: "POST " + doc + "/comments/c1/reopen"},
		{args: []string{"version", "list", "s1"}, want: "GET /api/skills/s1/versions"},
		{args: []string{"version", "get", "s1", "2"}, want: "GET /api/skills/s1/versions/2"},
		{args: []string{"version", "restore", "s1", "2"}, want: "POST /api/skills/s1/versions/2/restore"},
	})
}

func TestBlankMemberMatchesNobody(t *testing.T) {
	register := func(root *cobra.Command) {
		member := &cobra.Command{Use: "member"}
		root.AddCommand(member)
		addWorkspaceActions(root, member)
	}
	writes, err := runNamedAction(t, register, "", "member", "remove", " ", actionUUID, "--yes")
	if err == nil || len(writes) != 0 {
		t.Fatalf("err = %v, sent %q", err, writes)
	}
}

func TestSetRoleGuestProjects(t *testing.T) {
	base := "/api/workspaces/" + actionUUID + "/members/m1"
	both := []string{"PATCH " + base + ` {"project_ids":["a"],"role":"guest"}`, "PUT " + base + `/projects {"project_ids":["a"]}`}
	for name, tc := range map[string]struct {
		args      []string
		putStatus int
		want      []string
		wantErr   bool
	}{
		// Whatever the member list said, the grants are set explicitly.
		"guest":                  {[]string{"guest", "--project-ids", "a"}, http.StatusOK, both, false},
		"grants refused":         {[]string{"guest", "--project-ids", "a"}, http.StatusForbidden, both, true},
		"guest without projects": {[]string{"guest"}, http.StatusOK, nil, true},
		"projects on other role": {[]string{"member", "--project-ids", "a"}, http.StatusOK, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			var writes []string
			apiTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					io.WriteString(w, `[{"id":"m1","name":"Ada","role":"member"}]`)
					return
				}
				body, _ := io.ReadAll(r.Body)
				writes = append(writes, r.Method+" "+r.URL.Path+" "+string(body))
				if r.Method == http.MethodPut {
					w.WriteHeader(tc.putStatus)
				}
				io.WriteString(w, `{}`)
			})
			root, members := &cobra.Command{Use: "root"}, &cobra.Command{Use: "member"}
			root.AddCommand(members)
			addWorkspaceActions(root, members)
			root.SetOut(io.Discard)
			root.SetErr(io.Discard)
			root.SetArgs(append([]string{"member", "set-role", "Ada", tc.args[0], actionUUID}, tc.args[1:]...))
			err := root.Execute()
			if !slices.Equal(writes, tc.want) || (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, sent %q, want %q", err, writes, tc.want)
			}
		})
	}
}
