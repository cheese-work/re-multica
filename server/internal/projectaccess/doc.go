package projectaccess

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// DocMayRead preserves personal drafts and applies project membership to project docs.
// Missing projects and missing principals deny; a workspace role never opens a private project.
func DocMayRead(ctx context.Context, q *db.Queries, doc db.Doc, privateViewer pgtype.UUID, principals ...pgtype.UUID) (bool, error) {
	switch doc.Visibility {
	case "workspace":
		return true, nil
	case "private":
		return privateViewer.Valid && doc.OwnerID.Valid && privateViewer == doc.OwnerID, nil
	case "project":
		if !doc.ProjectID.Valid || len(principals) == 0 {
			return false, nil
		}
		if _, err := q.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{ID: doc.ProjectID, WorkspaceID: doc.WorkspaceID}); err != nil {
			return false, err
		}
		for _, userID := range principals {
			if !userID.Valid {
				return false, nil
			}
			m, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{UserID: userID, WorkspaceID: doc.WorkspaceID})
			if err != nil {
				return false, err
			}
			if IsGuestRole(m.Role) {
				return false, nil
			}
		}
		hidden, err := ForPrincipals(ctx, q, doc.WorkspaceID, principals...)
		return err == nil && hidden.CanSeeProject(doc.ProjectID), err
	default:
		return false, nil
	}
}

// DocReaders resolves the current audience without retaining positive access decisions.
func DocReaders(ctx context.Context, q *db.Queries, doc db.Doc) ([]string, error) {
	members, err := q.ListMembers(ctx, doc.WorkspaceID)
	if err != nil {
		return nil, err
	}
	readers := []string{}
	for _, m := range members {
		if IsGuestRole(m.Role) {
			continue
		}
		allowed, err := DocMayRead(ctx, q, doc, m.UserID, m.UserID)
		if err != nil {
			return nil, err
		}
		if allowed {
			readers = append(readers, util.UUIDToString(m.UserID))
		}
	}
	return readers, nil
}
