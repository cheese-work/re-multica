package runpreset

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckLaunchRefusesSettingsOutsideTheCeiling(t *testing.T) {
	d := doc(t)
	d.SandboxMax, d.CompactLimitMax = "workspace-write", 200000
	for _, tc := range []struct {
		args    string
		sandbox string
		compact int
		reason  string
	}{
		{"--sandbox workspace-write -c model_auto_compact_token_limit=200000", "workspace-write", 200000, ""},
		{"-c sandbox_mode=\"read-only\" --config=model_auto_compact_token_limit=1000", "read-only", 1000, ""},
		{"-s=read-only --config model_auto_compact_token_limit=200000", "read-only", 200000, ""},
		{"--sandbox workspace-write -c model_auto_compact_token_limit=200000 --unknown-control", "", 0, "uncomparable_control"},
		{"--sandbox workspace-write -c model_auto_compact_token_limit=200000 -c unknown_control=true", "", 0, "uncomparable_control"},
		{"--sandbox workspace-write -c model_auto_compact_token_limit=200000 -c windows.sandbox=elevated", "", 0, "uncomparable_control"},
		{"--sandbox workspace-write -c model_auto_compact_token_limit=200000 --config=windows.sandbox=unelevated", "", 0, "uncomparable_control"},
		{"--model x --sandbox workspace-write -c model_auto_compact_token_limit=200000", "", 0, "uncomparable_control"},
		{"'-c' 'sandbox_mode=read-only' -c model_auto_compact_token_limit=1", "", 0, "uncomparable_control"},
		{"--sandbox workspace-write -c model_auto_compact_token_limit=1 stray", "", 0, "uncomparable_control"},
		{"--sandbox=workspace-write -c model_auto_compact_token_limit=200001", "", 0, "compact_limit_above_cap"},
		{"--sandbox danger-full-access -c model_auto_compact_token_limit=1000", "", 0, "sandbox_above_ceiling"},
		{"-c model_auto_compact_token_limit=1000", "", 0, "sandbox_above_ceiling"},
		{"--sandbox workspace-write", "", 0, "compact_limit_unset"},
		{"--sandbox workspace-write -c sandbox_mode=read-only -c model_auto_compact_token_limit=1", "", 0, "conflicting_control"},
		{"-s workspace-write -s workspace-write -c model_auto_compact_token_limit=1", "", 0, "conflicting_control"},
		{"--sandbox workspace-write -c model_auto_compact_token_limit=1 -c model_auto_compact_token_limit=1", "", 0, "conflicting_control"},
		{"--sandbox workspace-write -c sandbox_workspace_write.network_access=true -c model_auto_compact_token_limit=1", "", 0, "uncomparable_control"},
		{"--sandbox workspace-write -c profile=wide -c model_auto_compact_token_limit=1", "", 0, "uncomparable_control"},
		{"--sandbox bogus -c model_auto_compact_token_limit=1", "", 0, "conflicting_control"},
		{"--sandbox workspace-write -c model_auto_compact_token_limit=-5", "", 0, "compact_limit_invalid"},
		{"--sandbox workspace-write --add-dir /etc -c model_auto_compact_token_limit=1", "", 0, "uncomparable_control"},
		{"--profile wide -c model_auto_compact_token_limit=1", "", 0, "uncomparable_control"},
		{"--full-auto -c model_auto_compact_token_limit=1", "", 0, "uncomparable_control"},
		{"--dangerously-bypass-approvals-and-sandbox", "", 0, "uncomparable_control"},
		{"--sandbox", "", 0, "conflicting_control"},
	} {
		sandbox, compact, err := d.CheckLaunch(strings.Fields(tc.args))
		if tc.reason == "" {
			if err != nil || sandbox != tc.sandbox || compact != tc.compact {
				t.Errorf("%q: %q %d %v, want %q %d", tc.args, sandbox, compact, err, tc.sandbox, tc.compact)
			}
		} else if !errors.Is(err, ErrLaunch) || !strings.HasSuffix(err.Error(), tc.reason) {
			t.Errorf("%q: %v, want %s", tc.args, err, tc.reason)
		}
	}
}

func TestCheckLaunchTreatsAnUnsetSandboxAsFullAccess(t *testing.T) {
	d := doc(t)
	if _, _, err := d.CheckLaunch(nil); !errors.Is(err, ErrLaunch) || !strings.HasSuffix(err.Error(), "launch_ceiling_missing") {
		t.Fatalf("no ceiling: %v", err)
	}
	d.SandboxMax = "danger-full-access"
	if sandbox, compact, err := d.CheckLaunch(nil); err != nil || sandbox != "danger-full-access" || compact != 0 {
		t.Fatalf("full-access ceiling without compact cap: %q %d %v", sandbox, compact, err)
	}
	if _, err := DecodeDocument([]byte(`{"sandbox_max": "workspace-write", "auto_compact_limit_max": 1}`)); err != nil {
		t.Fatalf("ceiling fields must decode: %v", err)
	}
}
