package handler

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// deliveryClass is the strictest class among the issue's merged pull requests.
// "" means unclassified (no readable delivery.toml, a non-GitHub pull request
// or no GitHub client), so the merge is not finished on its account (RC-308).
func (h *Handler) deliveryClass(ctx context.Context, workspaceID pgtype.UUID, prs []db.ListIssueLinkedPullRequestStatesRow) string {
	if h.DeployAncestry == nil {
		return ""
	}
	// Runs inside a webhook delivery, which GitHub gives ten seconds.
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	class := ghsnapshot.DeliveryNone
	for _, row := range prs {
		if row.Provider != "github" {
			return ""
		}
		var one string
		pr, err := h.Queries.GetGitHubPullRequestInWorkspace(ctx, db.GetGitHubPullRequestInWorkspaceParams{ID: row.ID, WorkspaceID: workspaceID})
		if err == nil {
			one, err = h.DeployAncestry.DeliveryClass(ctx, pr.InstallationID, pr.RepoOwner, pr.RepoName, pr.PrNumber)
		}
		if err != nil {
			slog.Info("delivery: pull request not classified", "err", err, "pr_id", uuidToString(row.ID))
			return ""
		}
		class = ghsnapshot.StricterDelivery(class, one)
	}
	return class
}
