package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// Health probe for the Codex provider path (RC-328): one tiny model turn that
// uses the same login, base URL and model as the daemon's tasks. Only the
// settings that pick the provider are carried over, so no MCP server, hook,
// instruction file or skill is loaded.

// ErrProbeUnavailable means no turn could be attempted, which says nothing
// about the provider.
var ErrProbeUnavailable = errors.New("provider probe unavailable")

const codexTurnProbeTimeout = 60 * time.Second

// Top-level config.toml keys that decide where a turn goes and who pays.
var codexProbeConfigKeys = []string{
	"model", "model_provider", "model_providers", "openai_base_url", "chatgpt_base_url",
	"preferred_auth_method", "forced_login_method", "cli_auth_credentials_store",
}

// CodexTurnProbe runs one probe and returns the tokens the turn reported.
type CodexTurnProbe func(ctx context.Context) (tokens int64, err error)

// NewCodexTurnProbe snapshots the provider settings of codexHome now, so the
// probe still works after that task's directory is gone.
func NewCodexTurnProbe(cmd Command, env map[string]string, model, codexHome string) (CodexTurnProbe, error) {
	raw, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var full map[string]any
	if err := toml.Unmarshal(raw, &full); err != nil {
		// The parse error can quote the file, which may hold a token.
		return nil, errors.New("parse codex config.toml")
	}
	kept := map[string]any{}
	for _, key := range codexProbeConfigKeys {
		if v, ok := full[key]; ok {
			kept[key] = v
		}
	}
	config, err := toml.Marshal(kept)
	if err != nil {
		return nil, err
	}
	// Resolved now: the task home only links to the shared login.
	auth, err := filepath.EvalSymlinks(filepath.Join(codexHome, "auth.json"))
	if errors.Is(err, os.ErrNotExist) {
		auth = ""
	} else if err != nil {
		return nil, err
	}
	var extraEnv []string
	for k, v := range env {
		extraEnv = append(extraEnv, k+"="+v)
	}
	sort.Strings(extraEnv)
	return func(ctx context.Context) (int64, error) {
		return runCodexTurnProbe(ctx, cmd, extraEnv, model, config, auth)
	}, nil
}

func runCodexTurnProbe(ctx context.Context, cmd Command, env []string, model string, config []byte, auth string) (int64, error) {
	unavailable := func(err error) (int64, error) { return 0, fmt.Errorf("%w: %w", ErrProbeUnavailable, err) }
	home, err := os.MkdirTemp("", RunTempPattern("multica-probe-home-", ""))
	if err != nil {
		return unavailable(err)
	}
	defer os.RemoveAll(home)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), config, 0o600); err != nil {
		return unavailable(err)
	}
	if auth != "" {
		// A link, never a copy: Codex rotates the refresh token in place.
		if err := os.Symlink(auth, filepath.Join(home, "auth.json")); err != nil {
			return unavailable(err)
		}
	}
	probeCmd, miseEnv, cleanup, err := prepareProbeCommand(ctx, cmd, "codex")
	if err != nil {
		return unavailable(err)
	}
	defer cleanup()

	args := []string{"exec", "--json", "--skip-git-repo-check", "--ephemeral", "--sandbox", "read-only"}
	for _, kv := range []string{
		`approval_policy="never"`, `model_reasoning_effort="low"`, `web_search="disabled"`, "project_doc_max_bytes=0",
		"features.shell_tool=false", "features.apps=false", "features.plugins=false", "features.hooks=false",
		"features.browser_use=false", "features.computer_use=false", "features.image_generation=false",
		"features.multi_agent=false", "features.goals=false", "features.tool_suggest=false",
	} {
		args = append(args, "-c", kv)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	args = append(args, "Reply with OK")
	env = append(append(miseEnv, env...), "CODEX_HOME="+home)
	stdout, _, runErr := runProbeCommand(ctx, codexTurnProbeTimeout, env, probeCmd, args...)
	return parseCodexTurnProbe(stdout, runErr)
}

// parseCodexTurnProbe succeeds only on a completed turn.
func parseCodexTurnProbe(stdout []byte, runErr error) (int64, error) {
	started := false
	scanner := bufio.NewScanner(bytes.NewReader(stdout))
	scanner.Buffer(nil, rateLimitProbeMaxBodyBytes)
	for scanner.Scan() {
		var event struct {
			Type  string `json:"type"`
			Usage struct {
				Input  int64 `json:"input_tokens"`
				Output int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		switch event.Type {
		case "thread.started":
			started = true
		case "turn.completed":
			return event.Usage.Input + event.Usage.Output, nil
		}
	}
	// A CLI that rejects the arguments never starts a thread. A timeout without
	// one is the provider not answering.
	if !started && !errors.Is(runErr, context.DeadlineExceeded) {
		return 0, fmt.Errorf("%w: codex exec did not start: %v", ErrProbeUnavailable, runErr)
	}
	return 0, fmt.Errorf("codex turn did not complete: %v", runErr)
}
