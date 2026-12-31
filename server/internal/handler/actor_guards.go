package handler

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// humanActorOnlyMessage is what an agent relays to its user when it hits a
// human-only route, so it names who has to act.
const humanActorOnlyMessage = "only a person signed in to Multica can do this, not an agent run or machine token; ask the user to do it themselves in Multica"

// RequireHumanActor rejects machine credentials on human-only route groups.
// Auth strips client-supplied X-Actor-Source and stamps task_token;
// that authoritative header distinguishes a machine acting for its human owner.
// resolveActor classifies workspace authorship and is not this authorization gate.
//
// Attach this middleware only to human-only scopes such as billing. Issue and
// chat routes permit authorized agent traffic. Classify new auth sources here
// when adding them; unknown values currently remain human-equivalent.
func RequireHumanActor(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isMachineCredentialActor(r) {
			writeError(w, http.StatusForbidden, humanActorOnlyMessage)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireLoginSession refuses every credential but a signed-in session.
func RequireLoginSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !middleware.IsLoginSession(r.Context()) {
			writeError(w, http.StatusForbidden, "this needs a signed-in session")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// actsAsAgent reports whether r is held to the agent rules that guard secrets
// (custom_env, mcp_config, agent MCP bindings). A machine credential counts
// even when resolveActor attributed the request to its owner.
func actsAsAgent(r *http.Request, actorType string) bool {
	return actorType == "agent" || isMachineCredentialActor(r)
}

// isMachineCredentialActor centralizes the authoritative actor-source check so
// sensitive handlers can keep a fail-closed backstop in addition to their
// router middleware. Unknown actor sources intentionally remain human-equivalent
// until their authentication branch is explicitly classified here.
func isMachineCredentialActor(r *http.Request) bool {
	// X-Actor-Source is server-set only. The auth middleware strips any
	// client-supplied value before stamping its own, so a recognized value here
	// is authoritative.
	switch r.Header.Get("X-Actor-Source") {
	case "task_token", "mcp":
		return true
	default:
		return false
	}
}

const workspaceManagerOnlyMessage = "Only workspace owners and admins can do this."

// RequireWorkspaceAction runs after workspace membership resolution.
func RequireWorkspaceAction(action capability.Capability) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return RequireHumanActor(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			member, ok := ctxMember(r.Context())
			if !ok || !capability.Can(member.Role, action, capability.Resource{Visible: true, Listed: true}) {
				writeError(w, http.StatusForbidden, workspaceManagerOnlyMessage)
				return
			}
			next.ServeHTTP(w, r)
		}))
	}
}

var errAppManagerRequired = errors.New(workspaceManagerOnlyMessage)

// PersonalAppConnectGate checks current membership in the workspace recorded
// in the verified callback state. New connections always belong to a workspace.
func (h *Handler) PersonalAppConnectGate(ctx context.Context, userID, workspaceID pgtype.UUID) error {
	if !workspaceID.Valid {
		return errAppManagerRequired
	}
	member, err := h.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		UserID: userID, WorkspaceID: workspaceID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errAppManagerRequired
	}
	if err != nil {
		return err
	}
	if !capability.Can(member.Role, capability.AppConnectionManage, capability.Resource{Visible: true}) {
		return errAppManagerRequired
	}
	return nil
}

func hasWorkspaceAction(workspaces []db.ListWorkspacesRow, action capability.Capability) bool {
	return slices.ContainsFunc(workspaces, func(ws db.ListWorkspacesRow) bool {
		return capability.Can(ws.Role, action, capability.Resource{Visible: true})
	})
}
