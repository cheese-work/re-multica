package transitiongate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type movingAgentKey struct{}

// WithMovingAgent carries the server-resolved actor, never a body field.
func WithMovingAgent(ctx context.Context, id pgtype.UUID) context.Context {
	return context.WithValue(ctx, movingAgentKey{}, id)
}

func checkPreview(ctx context.Context, q *db.Queries, workspaceID, issueID pgtype.UUID, to string, cands []candidate) error {
	proofs, err := q.ListPreviewProofsByIssue(ctx, db.ListPreviewProofsByIssueParams{WorkspaceID: workspaceID, IssueID: issueID})
	if err != nil {
		return fmt.Errorf("transition gate: load preview proofs: %w", err)
	}
	mover, _ := ctx.Value(movingAgentKey{}).(pgtype.UUID)
	for _, c := range cands {
		if !c.open {
			continue
		}
		covered := false
		for _, p := range proofs {
			if p.PullRequestID != c.id || p.HeadSha != c.head || p.WriterType != "agent" || !p.WriterID.Valid || p.WriterID == mover {
				continue
			}
			type previewStep struct {
				Passed *bool `json:"passed"`
			}
			var steps []previewStep
			if json.Unmarshal(p.Steps, &steps) != nil || len(steps) == 0 ||
				slices.ContainsFunc(steps, func(step previewStep) bool {
					return step.Passed == nil || !*step.Passed
				}) {
				continue
			}
			attachments, err := q.ListAttachmentsByIDs(ctx, db.ListAttachmentsByIDsParams{WorkspaceID: workspaceID, AttachmentIds: p.AttachmentIds})
			if err != nil {
				return fmt.Errorf("transition gate: load preview attachments: %w", err)
			}
			covered = slices.ContainsFunc(attachments, func(a db.Attachment) bool {
				return a.IssueID == issueID && strings.HasPrefix(a.ContentType, "video/")
			})
			if covered {
				break
			}
		}
		if !covered {
			return &Rejection{Code: "preview_proof_required", Status: to, PullRequest: c.url,
				Reason: fmt.Sprintf("%s needs passing preview proof at head %.12s from another agent with an existing video", c.url, c.head),
				Hint:   fmt.Sprintf("ask another agent to try this head and run: multica issue preview-proof add %s --pull-request %s --head-sha %s --preview-url URL --steps-file steps.json --attachment-id VIDEO_ID; every step must pass and the video must still be attached to this issue", issueID.String(), c.url, c.head)}
		}
	}
	return nil
}
