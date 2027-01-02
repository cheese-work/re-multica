package handler

import (
	"strings"

	"github.com/multica-ai/multica/server/internal/agentreview"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func allowsDeclaredReviewLab(pr db.GithubPullRequest) bool {
	if !strings.EqualFold(pr.RepoOwner, "cheese-work") {
		return false
	}
	switch strings.ToLower(pr.RepoName) {
	case "re-multica", "doop", "dotfiles-agents":
		return true
	}
	return false
}

func isReviewPRAuthor(opener, actor agentReviewGitActor) bool {
	return opener.Type == "User" && actor.Type == "User" && opener.Login != "" && strings.EqualFold(opener.Login, actor.Login)
}

// Only the human PR opener's verified signature anchors a declaration to an
// identity. GitHub's email-based author association alone cannot do that.
func declaredReviewLab(opener agentReviewGitActor, commit agentReviewCommit) string {
	if len(commit.Parents) > 1 || !agentReviewSHA.MatchString(commit.SHA) || !commit.Commit.Verification.Verified ||
		!isReviewPRAuthor(opener, commit.Author) || !isReviewPRAuthor(opener, commit.Committer) ||
		managedReviewAuthor(commit.Commit.Author.Name) || managedReviewAuthor(commit.Commit.Committer.Name) {
		return ""
	}
	message := strings.ReplaceAll(strings.TrimSpace(commit.Commit.Message), "\r\n", "\n")
	separator := strings.LastIndex(message, "\n\n")
	if separator < 0 {
		return ""
	}
	var model string
	var found bool
	for _, line := range strings.Split(message[separator+2:], "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || strings.ContainsAny(key, " \t") || key == "" {
			return ""
		}
		if strings.EqualFold(key, "Agent-Model") {
			if found {
				return ""
			}
			model, found = strings.TrimSpace(value), true
		}
	}
	if strings.ContainsAny(model, " \t") {
		return ""
	}
	return agentreview.LabForModel(model)
}

func managedReviewAuthor(name string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(name)), "(multica)")
}
