package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadSandboxStateTracksWrapperConfiguration(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(bin, "codex")
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(shim, "#!/bin/sh\nexec \"$(dirname \"$0\")/../rc-run\" codex \"$@\"\n")
	write(filepath.Join(root, "rc-run"), "#!/usr/bin/python3 -I\n")
	for _, test := range []struct{ config, want string }{
		{"", ""},
		{"sandbox = \"on\"\n", "on"},
		{"sandbox = \"off\"\n", "off"},
		{"sandbox = true\n", ""},
		{"sandbox = [", ""},
	} {
		write(filepath.Join(root, "rc-run.toml"), test.config)
		if got := readSandboxState(shim, "codex"); got != test.want {
			t.Errorf("config %q: got %q, want %q", test.config, got, test.want)
		}
	}
	write(filepath.Join(root, "rc-run.toml"), "sandbox = \"on\"")
	write(shim, "#!/bin/sh\nexec /usr/bin/codex \"$@\"\n")
	if got := readSandboxState(shim, "codex"); got != "" {
		t.Errorf("unrecognized launcher reported %q", got)
	}
}
