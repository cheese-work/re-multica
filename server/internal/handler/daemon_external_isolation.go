package handler

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func (h *Handler) requireExternalRunIsolation(ctx context.Context, qtx *db.Queries, taskID, workspaceID pgtype.UUID) error {
	flagCtx := featureflag.WithEvalContext(ctx, featureflag.EvalContext{WorkspaceID: uuidToString(workspaceID)})
	if !h.FeatureFlags.IsEnabled(flagCtx, featureflags.ExternalRunIsolation, false) {
		return nil
	}
	required, err := qtx.TaskRequiresExternalRunIsolation(ctx, taskID)
	if err != nil {
		return fmt.Errorf("check external run isolation: %w", err)
	}
	// Until the daemon can verify the launcher for a specific run, a runtime
	// registration or a metadata claim cannot satisfy this requirement.
	if required {
		return &service.ClaimDeliveryAuthzError{
			Reason: "error_external_run_isolation_required",
			Detail: "This run requires a verified isolated runtime.",
		}
	}
	return nil
}
