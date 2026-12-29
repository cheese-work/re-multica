package handler

import (
	"context"
	"log/slog"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func logUnresolvedRunRoom(ctx context.Context, task db.AgentTaskQueue) {
	if !task.RunProjectResolved || !task.FirstHumanID.Valid {
		slog.WarnContext(ctx, "run room audit incomplete snapshot",
			"task_id", uuidToString(task.ID), "run_project_id", uuidToString(task.RunProjectID),
			"first_human_id", uuidToString(task.FirstHumanID))
	}
}

func runRoomTaskID(r *http.Request) pgtype.UUID {
	p, ok := middleware.PrincipalFromContext(r.Context())
	if !ok || p.CredentialType != middleware.CredentialTaskToken {
		return pgtype.UUID{}
	}
	id, _ := util.ParseUUID(p.TaskID)
	return id
}

type runRoomRead struct {
	task    db.AgentTaskQueue
	private []pgtype.UUID
}

// observeRunRoom records a decision at an existing resource lookup. Its
// result is independent of the caller's existing authorization decision.
func (h *Handler) observeRunRoom(r *http.Request, workspaceID string, target pgtype.UUID) {
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	taskID := runRoomTaskID(r)
	if !taskID.Valid || (read && !target.Valid) {
		return
	}
	ws, err := util.ParseUUID(workspaceID)
	if err != nil {
		return
	}
	ctx := r.Context()
	var scope db.GetRunRoomAuditScopeRow
	cached := false
	if reads := requestReadsFrom(ctx); read && reads != nil {
		if snapshot, ok := reads.runRoomByWorkspace.get(ws); ok {
			if !slices.Contains(snapshot.private, target) {
				return
			}
			if snapshot.task.ID == taskID {
				scope.RunProjectID, scope.RunProjectResolved = snapshot.task.RunProjectID, snapshot.task.RunProjectResolved
				scope.TargetVisibility = projectaccess.VisibilityPrivate
				cached = true
			}
		}
	}
	if !cached {
		scope, err = h.Queries.GetRunRoomAuditScope(ctx, db.GetRunRoomAuditScopeParams{
			TaskID: taskID, WorkspaceID: ws, TargetProjectID: target,
		})
	}
	if err != nil || !scope.RunProjectResolved ||
		(!read && scope.RunProjectID.Valid && scope.SourceVisibility == "") ||
		(target.Valid && scope.TargetVisibility == "") {
		slog.WarnContext(ctx, "run room audit unresolved",
			"task_id", uuidToString(taskID), "target_project_id", uuidToString(target))
		return
	}
	if scope.RunProjectID == target {
		return
	}
	message := "run room audit would refuse write"
	wouldRefuse := scope.SourceVisibility == projectaccess.VisibilityPrivate
	if read {
		message = "run room audit would refuse read"
		wouldRefuse = scope.TargetVisibility == projectaccess.VisibilityPrivate
	}
	if wouldRefuse {
		slog.WarnContext(ctx, message,
			"task_id", uuidToString(taskID), "run_project_id", uuidToString(scope.RunProjectID),
			"target_project_id", uuidToString(target))
	}
}
