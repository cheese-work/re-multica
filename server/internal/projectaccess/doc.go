package projectaccess

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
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
		hidden, ok, err := docProjectAccess(ctx, q, doc.WorkspaceID, principals)
		return ok && err == nil && hidden.CanSeeProject(doc.ProjectID), err
	default:
		return false, nil
	}
}

// DocReaders resolves the current audience without retaining positive access decisions.
func DocReaders(ctx context.Context, q *db.Queries, doc db.Doc) ([]string, error) {
	members, err := q.ListDocReaders(ctx, db.ListDocReadersParams{WorkspaceID: doc.WorkspaceID, Visibility: doc.Visibility, OwnerID: doc.OwnerID, ProjectID: doc.ProjectID})
	if err != nil {
		return nil, err
	}
	readers := []string{}
	for _, m := range members {
		if capability.Can(m.Role, capability.DocRead, capability.Resource{Visible: true, Listed: true}) {
			readers = append(readers, m.ReaderID)
		}
	}
	return readers, nil
}

// Resolve list access once per request, rather than once for every project.
func DocProjects(ctx context.Context, q *db.Queries, workspace pgtype.UUID, principals ...pgtype.UUID) ([]pgtype.UUID, error) {
	hidden, ok, err := docProjectAccess(ctx, q, workspace, principals)
	if err != nil || !ok {
		return []pgtype.UUID{}, err
	}
	return q.ListDocReadableProjectIDs(ctx, db.ListDocReadableProjectIDsParams{WorkspaceID: workspace, HiddenProjectIds: hidden.Param()})
}

func docProjectAccess(ctx context.Context, q *db.Queries, workspace pgtype.UUID, principals []pgtype.UUID) (Hidden, bool, error) {
	if len(principals) == 0 {
		return Hidden{}, false, nil
	}
	for _, userID := range principals {
		member, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{UserID: userID, WorkspaceID: workspace})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !capability.Can(member.Role, capability.DocRead, capability.Resource{Visible: true, Listed: true})) {
			return Hidden{}, false, nil
		}
		if err != nil {
			return Hidden{}, false, err
		}
	}
	hidden, err := ForPrincipals(ctx, q, workspace, principals...)
	return hidden, err == nil, err
}
