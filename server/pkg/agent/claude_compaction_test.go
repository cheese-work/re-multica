package agent

import (
	"os"
	"path/filepath"
	"slices"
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
