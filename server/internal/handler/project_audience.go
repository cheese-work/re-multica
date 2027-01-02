package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type projectAudienceError struct {
	status        int
	code, message string
}

func (e *projectAudienceError) Error() string { return e.message }

var errAudienceChanged = &projectAudienceError{
	http.StatusConflict, "project_audience_changed", "the project changed; reload and try again",
}

func audienceError(err error) *projectAudienceError {
	var denial *projectAudienceError
	errors.As(err, &denial)
	return denial
}

func writeAudienceError(w http.ResponseWriter, err error) bool {
	denial := audienceError(err)
	if denial == nil {
		return false
	}
	writeErrorCode(w, denial.status, denial.code, denial.message)
	return true
}

func audienceApproval(r *http.Request, confirmed bool) error {
	principal, _ := middleware.PrincipalFromContext(r.Context())
	session := principal.CredentialType == middleware.CredentialSessionCookie ||
		principal.CredentialType == middleware.CredentialSessionBearer
	if !session || isMachineCredentialActor(r) {
		return &projectAudienceError{http.StatusForbidden, "audience_human_required", "a signed-in person must confirm the change in audience"}
	}
	if !confirmed {
		return &projectAudienceError{http.StatusConflict, "audience_confirmation_required", "this change lets more people see the content. Confirm to continue."}
	}
	return nil
}

type issueProjectMoveKey struct{}

type issueProjectMove struct {
	source                  pgtype.UUID
	approval                error
	repositoryLossConfirmed bool
	machine                 bool
	hiddenProjects          func(pgtype.UUID) (projectaccess.Hidden, error)
}

func (h *Handler) withIssueProjectMove(ctx context.Context, r *http.Request, source pgtype.UUID, fields map[string]json.RawMessage, actorType string, confirmed, repositoryLossConfirmed bool) context.Context {
	if _, ok := fields["project_id"]; !ok {
		return ctx
	}
	principal, _ := middleware.PrincipalFromContext(r.Context())
	machine := actsAsAgent(r, actorType) || principal.CredentialType == middleware.CredentialTaskToken ||
		principal.CredentialType == middleware.CredentialMCPOAuth || principal.CredentialType == middleware.CredentialDaemonToken
	return context.WithValue(ctx, issueProjectMoveKey{}, issueProjectMove{
		source: source, approval: audienceApproval(r, confirmed),
		repositoryLossConfirmed: repositoryLossConfirmed, machine: machine,
		hiddenProjects: func(workspace pgtype.UUID) (projectaccess.Hidden, error) {
			return h.hiddenProjects(r, uuidToString(workspace))
		},
	})
}

func checkProjectMove(ctx context.Context, q *db.Queries, workspace, source, target pgtype.UUID, approval error) error {
	if !source.Valid || source == target {
		return nil
	}

	ids := []pgtype.UUID{source}
	if target.Valid {
		ids = append(ids, target)
	}
	projects, err := q.LockProjectsForAudienceCheck(ctx, db.LockProjectsForAudienceCheckParams{WorkspaceID: workspace, ProjectIds: ids})
	if err != nil {
		return err
	}
	if len(projects) != len(ids) {
		return errAudienceChanged
	}
	var sourcePrivate, targetPrivate bool
	for _, project := range projects {
		if project.ID == source {
			sourcePrivate = project.Visibility == projectaccess.VisibilityPrivate
		} else {
			targetPrivate = project.Visibility == projectaccess.VisibilityPrivate
		}
	}
	if !sourcePrivate || approval == nil {
		return nil
	}
	if targetPrivate {
		addsReaders, err := q.ProjectMoveAddsReaders(ctx, db.ProjectMoveAddsReadersParams{
			WorkspaceID: workspace, SourceProjectID: source, TargetProjectID: target,
		})
		if err != nil || !addsReaders {
			return err
		}
	}
	return approval
}
