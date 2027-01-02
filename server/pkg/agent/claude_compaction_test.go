package agent

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

func TestClaudePreservesLowerCompactionLimit(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"autoCompactWindow":170000}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, window  string
		prefix, extra []string
		want          string
	}{
		{name: "user settings", want: "170000"},
		{name: "settings argument", extra: []string{"--settings", `{"autoCompactWindow":160000}`}, want: "160000"},
		{name: "profile and defaults", prefix: []string{"--autocompact=145k"}, extra: []string{"--autocompact", "150000"}, want: "145000"},
		{name: "environment", window: "135000", want: "135000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := claudeBackend{cfg: Config{Env: map[string]string{"CLAUDE_CONFIG_DIR": home, "CLAUDE_CODE_AUTO_COMPACT_WINDOW": tc.window}, LaunchPrefix: tc.prefix}}
			args := []string{"--autocompact", "200000"}
			got := backend.preserveClaudeCompactionLimit(ExecOptions{ExtraArgs: tc.extra, CustomArgs: args})
			if !slices.Equal(got, []string{"--autocompact", tc.want}) || args[1] != "200000" {
				t.Fatalf("got %q, saved args %q, want limit %s", got, args, tc.want)
			}
		})
	}
}

func TestClaudeCompactionFlagMinimum(t *testing.T) {
	for _, tc := range []struct {
		name, value, want string
	}{
		{name: "below minimum", value: "99999", want: "100000"},
		{name: "at minimum", value: "100000", want: "100000"},
		{name: "empty", want: "200000"},
		{name: "text", value: "text", want: "200000"},
	} {
		for _, source := range []string{"environment", "settings"} {
			t.Run(source+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				env := map[string]string{"CLAUDE_CONFIG_DIR": dir, "CLAUDE_CODE_AUTO_COMPACT_WINDOW": ""}
				if source == "environment" {
					env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] = tc.value
				} else {
					settings, err := json.Marshal(map[string]string{"autoCompactWindow": tc.value})
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, "settings.json"), settings, 0600); err != nil {
						t.Fatal(err)
					}
				}
				backend := claudeBackend{cfg: Config{Env: env}}
				got := backend.preserveClaudeCompactionLimit(ExecOptions{CustomArgs: []string{"--autocompact", "200000"}})
				if !slices.Equal(got, []string{"--autocompact", tc.want}) {
					t.Fatalf("got %q, want --autocompact %s", got, tc.want)
				}
			})
		}
	}
}

func TestClaudeCompactionFlagValues(t *testing.T) {
	data, err := os.ReadFile("testdata/claude_compaction.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Value             string
		Tokens, Effective int
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	backend := claudeBackend{cfg: Config{Env: map[string]string{"CLAUDE_CONFIG_DIR": t.TempDir(), "CLAUDE_CODE_AUTO_COMPACT_WINDOW": ""}}}
	for _, tc := range cases {
		t.Run(strconv.Quote(tc.Value), func(t *testing.T) {
			if tokens := claudeCompactionFlagTokens(tc.Value); tokens != tc.Tokens {
				t.Fatalf("parsed %d tokens, want %d", tokens, tc.Tokens)
			}
			if tc.Tokens == 0 && tc.Value != "auto" {
				legacy := ExecOptions{CustomArgs: []string{"--verbose", "--autocompact", tc.Value}}
				if got := backend.preserveClaudeCompactionLimit(legacy); !slices.Equal(got, []string{"--verbose"}) {
					t.Errorf("invalid legacy pair reached launch args %q", got)
				}
			}
			for _, source := range []string{"profile", "extra args"} {
				t.Run(source, func(t *testing.T) {
					profile, extra := "text", "text"
					if source == "profile" {
						profile = tc.Value
					} else {
						extra = tc.Value
					}
					backend.cfg.LaunchPrefix = []string{"--autocompact=" + profile}
					opts := ExecOptions{
						ExtraArgs:  []string{"--autocompact", extra, "--autocompact", "--max-budget-usd", "1.00"},
						CustomArgs: []string{"--autocompact", "200000"},
					}
					opts.CustomArgs = backend.preserveClaudeCompactionLimit(opts)
					args := backend.claudeCommandAt("claude", opts).Argv(buildClaudeArgs(opts, slog.Default())...)
					want := []string{"--max-budget-usd", "1.00", "--autocompact", strconv.Itoa(tc.Effective)}
					if !slices.Equal(args[len(args)-len(want):], want) {
						t.Errorf("launch args = %q, want suffix %q", args, want)
					}
					withoutFlag, _ := SplitClaudeCompactionArgs(args)
					if len(args)-len(withoutFlag) != 2 {
						t.Errorf("launch args = %q, want one compaction flag", args)
					}
				})
			}
		})
	}
}
