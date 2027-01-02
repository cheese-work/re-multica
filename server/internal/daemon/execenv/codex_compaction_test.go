package execenv

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCodexCompactionLimit(t *testing.T) {
	home := t.TempDir()
	config := []byte("profile = 'small'\nmodel_auto_compact_token_limit = 150_000\n[profiles.small]\nmodel_auto_compact_token_limit = 120_000\n")
	if err := os.WriteFile(filepath.Join(home, "config.toml"), config, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		args        []string
		limit, last int
	}{
		{"default profile", []string{"-c", "model_auto_compact_token_limit=200000"}, 120_000, 200_000},
		{"selected profile", []string{"--profile=other", "-c", "model_auto_compact_token_limit=200000"}, 150_000, 200_000},
		{"earlier CLI override", []string{"-c", "model_auto_compact_token_limit=110_000", "--config=model_auto_compact_token_limit=200000"}, 110_000, 200_000},
		{"no override", nil, 120_000, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limit, last := CodexCompactionLimit(home, tc.args)
			if limit != tc.limit || last != tc.last {
				t.Fatalf("got (%d, %d), want (%d, %d)", limit, last, tc.limit, tc.last)
			}
		})
	}
}
