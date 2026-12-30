package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
)

func TestBrowserLoginWorkspace(t *testing.T) {
	const first = "11111111-1111-4111-8111-111111111111"
	const second = "22222222-2222-4222-8222-222222222222"
	for _, tc := range []struct {
		name, flag, env, want, failure      string
		onboarding, denied, mismatch, setup bool
	}{
		{name: "setup saved workspace", setup: true, want: second},
		{name: "setup override", setup: true, env: first, want: first},
		{name: "setup refused", setup: true, want: second, denied: true, failure: "login --token"},
		{name: "choose second", flag: second, env: first, want: second},
		{name: "environment", env: first, want: first},
		{name: "ambiguous despite prior profile", failure: "--workspace-id"},
		{name: "not a member", flag: "33333333-3333-4333-8333-333333333333", failure: "--workspace-id"},
		{name: "first workspace", onboarding: true, want: first},
		{name: "refused", flag: first, want: first, denied: true, failure: "login --token"},
		{name: "different response workspace", flag: second, want: second, mismatch: true, failure: "workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lists, posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/workspaces":
					if r.Header.Get("Authorization") != "Bearer browser" {
						t.Error("expected session discovery")
					}
					n := lists.Add(1)
					if tc.onboarding && n == 1 {
						_, _ = w.Write([]byte("[]"))
						return
					}
					rows := []map[string]string{{"id": first, "name": "Alpha"}}
					if !tc.onboarding {
						rows = append(rows, map[string]string{"id": second, "name": "Beta"})
					}
					_ = json.NewEncoder(w).Encode(rows)
				case "/api/tokens":
					posts.Add(1)
					var body struct {
						Workspace string `json:"workspace_id"`
						Days      int    `json:"expires_in_days"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Workspace != tc.want || body.Days != 90 || tc.want == "" || (tc.onboarding && lists.Load() < 2) {
						t.Error("unexpected token request")
					}
					if tc.denied {
						http.Error(w, `{"code":"unsupported_confirmation_operation"}`, 403)
						return
					}
					scope := tc.want
					if tc.mismatch {
						scope = first
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"token": "mul_new", "workspace_id": scope})
				case "/api/me":
					_ = json.NewEncoder(w).Encode(map[string]string{"name": "Ada"})
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			isolateRemoteLoginTest(t, srv.URL)
			t.Setenv("PATH", t.TempDir())
			t.Setenv("MULTICA_WORKSPACE_ID", tc.env)
			cmd := newLoginTestCmd()
			cmd.Flags().String("workspace-id", "", "")
			if tc.flag != "" {
				if err := cmd.Flags().Set("workspace-id", tc.flag); err != nil {
					t.Fatal(err)
				}
			}
			old := cli.CLIConfig{ServerURL: srv.URL, WorkspaceID: first, Token: "mul_old", DeviceName: "laptop"}
			if tc.setup {
				old.WorkspaceID = second
			}
			profile := resolveProfile(cmd)
			if err := cli.SaveCLIConfigForProfile(old, profile); err != nil {
				t.Fatal(err)
			}
			if tc.setup {
				cmd.Use = "setup"
				if err := saveSetupTarget(profile, srv.URL, "https://app.example.test", old); err != nil {
					t.Fatal(err)
				}
			}
			err := finishBrowserLogin(cmd, srv.URL, "https://app.example.test", "browser")
			if tc.failure == "" && err != nil || tc.failure != "" && (err == nil || !strings.Contains(cli.FormatError(err, false), tc.failure)) {
				t.Fatalf("login error %v, want %q", err, tc.failure)
			}
			cfg, err := cli.LoadCLIConfigForProfile(profile)
			if err != nil || cfg.DeviceName != old.DeviceName {
				t.Fatal("lost profile settings")
			}
			if tc.failure != "" {
				if cfg.Token != old.Token || cfg.WorkspaceID != old.WorkspaceID || (tc.want == "" && posts.Load() != 0) {
					t.Fatal("failed sign-in changed profile or minted without selection")
				}
			} else if cfg.Token != "mul_new" || cfg.WorkspaceID != tc.want || posts.Load() != 1 {
				t.Fatal("missing selected workspace or credential")
			}
		})
	}
}
