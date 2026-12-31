package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

const (
	enrollmentTestWorkspace = "00000000-0000-4000-8000-000000000002"
	enrollmentTestRequest   = "00000000-0000-4000-8000-000000000001"
	enrollmentTestCode      = "ABCD2345"
	enrollmentTestSecret    = "an_opaque_device_secret_that_never_gets_printed"
)

func enrollmentTestCommand(out *bytes.Buffer) *cobra.Command {
	cmd := newRemoteLoginTestCmd()
	cmd.RunE = runLogin
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.Flags().String("workspace-id", "", "Workspace ID")
	addEnrollmentLoginFlag(cmd)
	return cmd
}

func TestEnrollmentLoginFlagHidden(t *testing.T) {
	flag := loginCmd.Flags().Lookup("enroll")
	if flag == nil || !flag.Hidden || strings.Contains(loginCmd.UsageString(), "--enroll") {
		t.Fatal("login must register --enroll and keep it out of help")
	}
	if setupSelfHostCmd.Flags().Lookup("enroll") != nil {
		t.Fatal("setup must not register --enroll")
	}
}

func TestEnrollmentLoginDecision(t *testing.T) {
	for _, tc := range []struct {
		name, state, want string
		startHTTP         int
		pollHTTP          int
		cancel, timeout   bool
	}{
		{name: "approved", state: "approved", want: "cannot issue a machine credential yet"},
		{name: "denied", state: "denied", want: "denied. Contact a workspace admin"},
		{name: "expired", state: "expired", want: "expired. Run"},
		{name: "rate limited", pollHTTP: http.StatusTooManyRequests, want: "Wait a minute"},
		{name: "disabled", startHTTP: http.StatusNotFound, want: "not supported by this server"},
		{name: "redirect", pollHTTP: http.StatusTemporaryRedirect, want: "Check your connection"},
		{name: "network failure", pollHTTP: -1, want: "Check your connection"},
		{name: "interrupt", cancel: true, want: "interrupted. Run"},
		{name: "deadline", timeout: true, want: "expired. Run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.timeout {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, time.Second)
				defer stop()
			}
			var firstPoll time.Time
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" {
					t.Error("enrollment requests must be unauthenticated JSON POSTs without a query")
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error("invalid request body")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch r.URL.Path {
				case "/auth/cli-login/enrollment/start":
					host, _ := os.Hostname()
					if !reflect.DeepEqual(body, map[string]string{"workspace_id": enrollmentTestWorkspace, "host_label": strings.TrimSpace(host)}) {
						t.Error("start did not send the workspace and hostname")
					}
					if tc.startHTTP != 0 {
						w.WriteHeader(tc.startHTTP)
						return
					}
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]string{"request_id": enrollmentTestRequest, "match_code": enrollmentTestCode, "device_secret": enrollmentTestSecret})
				case "/auth/cli-login/enrollment/poll":
					if !reflect.DeepEqual(body, map[string]string{"device_secret": enrollmentTestSecret}) {
						t.Error("poll did not send only the device secret in the body")
					}
					switch {
					case tc.cancel:
						cancel()
						<-r.Context().Done()
					case tc.pollHTTP == -1:
						conn, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						_ = conn.Close()
					case tc.pollHTTP == http.StatusTemporaryRedirect:
						http.Redirect(w, r, "/unexpected-redirect", tc.pollHTTP)
					case tc.pollHTTP != 0:
						http.Error(w, enrollmentTestSecret, tc.pollHTTP)
					case firstPoll.IsZero():
						firstPoll = time.Now()
						fmt.Fprintln(w, `{"status":"pending"}`)
					default:
						if time.Since(firstPoll) < time.Second {
							t.Error("enrollment polls exceeded the server's rate limit")
						}
						_ = json.NewEncoder(w).Encode(map[string]string{"status": tc.state})
					}
				default:
					t.Errorf("unexpected enrollment request path %q", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			isolateRemoteLoginTest(t, srv.URL)
			configPath := filepath.Join(os.Getenv("HOME"), ".multica", "config.json")
			if err := cli.SaveCLIConfigForProfile(cli.CLIConfig{Token: "existing-user-session"}, ""); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			cmd := enrollmentTestCommand(&out)
			cmd.SetArgs([]string{"--enroll", "--workspace-id", enrollmentTestWorkspace})
			err = cmd.ExecuteContext(ctx)
			if err == nil || !strings.Contains(cli.FormatError(err, true), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
			printed := out.String() + cli.FormatError(err, true)
			if tc.startHTTP == 0 && !tc.timeout {
				if !strings.Contains(out.String(), "https://app.example.test/cli/authorize?request_id="+enrollmentTestRequest+"&workspace_id="+enrollmentTestWorkspace+"\n") || !strings.Contains(out.String(), enrollmentTestCode) {
					t.Fatal("missing approval link or match code")
				}
			}
			after, err := os.ReadFile(configPath)
			if err != nil || !bytes.Equal(before, after) || strings.Contains(string(after), enrollmentTestSecret) || strings.Contains(printed, enrollmentTestSecret) {
				t.Fatal("enrollment changed the login config or exposed the device secret")
			}
		})
	}
}
