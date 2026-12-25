package handler

import (
	"context"
	"testing"
)

func TestDisplayGitHubBotLogin(t *testing.T) {
	// No App credentials, so the slug comes from the env and nothing is fetched.
	t.Setenv("GITHUB_APP_ID", "")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", "")
	for slug, want := range map[string]string{"": "", "acme-dev": "acme-dev[bot]"} {
		t.Setenv("GITHUB_APP_SLUG", slug)
		if got := displayGitHubBotLogin(context.Background()); got != want {
			t.Errorf("GITHUB_APP_SLUG=%q: bot login = %q, want %q", slug, got, want)
		}
	}
}
