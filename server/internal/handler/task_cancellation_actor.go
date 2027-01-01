package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/internal/middleware"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// taskCancellationActor snapshots the authenticated actor's display name for
// run history. Identity resolution is best-effort display metadata: the actor
// type and id still persist if the name lookup loses a concurrent race.
func (h *Handler) taskCancellationActor(
	ctx context.Context,
	actorType string,
	actorID string,
) service.TaskCancellationActor {
	actor := service.TaskCancellationActor{Type: actorType, Source: runActionSource(ctx)}
	id, err := util.ParseUUID(actorID)
	if err != nil {
		return actor
	}
	actor.ID = id
	switch actorType {
	case "member":
		if user, err := h.Queries.GetUser(ctx, id); err == nil {
			actor.Name = user.Name
		}
	case "agent":
		if agent, err := h.Queries.GetAgent(ctx, id); err == nil {
			actor.Name = agent.Name
		}
	}
	return actor
}

// runActionSource keeps authentication facts separate from client metadata.
func runActionSource(ctx context.Context) service.RunActionSource {
	principal, _ := middleware.PrincipalFromContext(ctx)
	platform, _, _ := middleware.ClientMetadataFromContext(ctx)
	switch platform {
	case "web", "cli", "desktop", "mobile", "ios", "android", "server", "":
	default:
		platform = "unknown"
	}
	return service.RunActionSource{
		CredentialType: string(principal.CredentialType),
		ClientPlatform: platform,
	}
}

func cancellationSource(w http.ResponseWriter, r *http.Request) (service.RunActionSource, bool) {
	source := runActionSource(r.Context())
	var input struct {
		Reason string `json:"reason"`
	}
	if r.Body != nil {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		if err := decoder.Decode(&input); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid cancellation request body")
			return source, false
		}
	}
	switch middleware.CredentialType(source.CredentialType) {
	case middleware.CredentialPAT, middleware.CredentialMCPOAuth:
		source.Reason = strings.TrimSpace(util.SanitizeTextForPostgres(input.Reason))
		if utf8.RuneCountInString(source.Reason) > 500 {
			writeError(w, http.StatusBadRequest, "cancellation reason exceeds 500 characters")
			return source, false
		}
		// Older personal-token clients may omit a reason during the
		// compatibility release. Keep it empty for localized display.
	}
	return source, true
}

func runActionDetails(source service.RunActionSource, task db.AgentTaskQueue) map[string]string {
	return map[string]string{
		"task_id":         uuidToString(task.ID),
		"agent_id":        uuidToString(task.AgentID),
		"credential_type": source.CredentialType,
		"client_platform": source.ClientPlatform,
		"reason":          source.Reason,
	}
}
