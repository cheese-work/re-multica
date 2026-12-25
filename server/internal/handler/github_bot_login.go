package handler

import "context"

// displayGitHubBotLogin is the bot login of this server's GitHub App for UI
// copy, or "" when the App is unknown. githubBotIdentity is not reused here
// because it falls back to the upstream bot name, which the UI must not show
// for a different App.
func displayGitHubBotLogin(ctx context.Context) string {
	if slug := effectiveGitHubAppSlug(ctx); slug != "" {
		return slug + "[bot]"
	}
	return ""
}
