package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCodexTurnProbeCarriesOnlyProviderSettings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fixture")
	}
	codexHome, seen := t.TempDir(), t.TempDir()
	mustWrite := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(filepath.Join(codexHome, "config.toml"), `model = "m1"
model_provider = "relay"
[model_providers.relay]
base_url = "http://relay.invalid/v1"
[mcp_servers.tool]
command = "tool"
`)
	mustWrite(filepath.Join(codexHome, "auth.json"), "{}")
	fake := filepath.Join(t.TempDir(), "codex")
	writeTestExecutable(t, fake, []byte(`#!/bin/sh
cp "$CODEX_HOME/config.toml" "$SEEN/config.toml"
test -L "$CODEX_HOME/auth.json" && : > "$SEEN/linked"
echo "$@" > "$SEEN/args"
echo '{"type":"thread.started"}'
echo '{"type":"turn.completed","usage":{"input_tokens":40,"output_tokens":2}}'
`))
	probe, err := NewCodexTurnProbe(Command{Path: fake}, map[string]string{"SEEN": seen}, "m2", codexHome)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := probe(context.Background())
	if err != nil || tokens != 42 {
		t.Fatalf("tokens=%d err=%v", tokens, err)
	}
	read := func(name string) string {
		raw, err := os.ReadFile(filepath.Join(seen, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if config := read("config.toml"); !strings.Contains(config, "relay.invalid") || strings.Contains(config, "mcp_servers") {
		t.Fatalf("probe config = %s", config)
	}
	if args := read("args"); !strings.Contains(args, "--model m2") || !strings.Contains(args, "--ephemeral") {
		t.Fatalf("args = %s", args)
	}
	read("linked")
}

func TestParseCodexTurnProbe(t *testing.T) {
	started := []byte(`{"type":"thread.started"}` + "\n" + `{"type":"turn.started"}`)
	if _, err := parseCodexTurnProbe(started, context.DeadlineExceeded); err == nil || errors.Is(err, ErrProbeUnavailable) {
		t.Fatalf("no reply must be a provider failure, got %v", err)
	}
	if _, err := parseCodexTurnProbe(nil, errors.New("exit status 2")); !errors.Is(err, ErrProbeUnavailable) {
		t.Fatalf("a rejected command line must be unavailable, got %v", err)
	}
}
