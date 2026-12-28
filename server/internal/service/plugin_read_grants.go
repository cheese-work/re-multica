package service

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/plugincontract"
	"slices"
	"strings"
)

// The artifact fixes capabilities; a human admin may additionally name private
// resources at install time. Named read grants never authorize another capability.
func (s *PluginService) installationReadScopes(ctx context.Context, workspaceID, userID pgtype.UUID, manifestScopes, grantedScopes []string) ([]byte, error) {
	manifestScopes, err := canonicalReadScopes(manifestScopes)
	if err != nil {
		return nil, err
	}
	grantedScopes, err = canonicalReadScopes(grantedScopes)
	if err != nil {
		return nil, err
	}
	declared := make([]string, 0, len(grantedScopes))
	seen := map[string]bool{}
	named := false
	for _, scope := range grantedScopes {
		if seen[scope] {
			return nil, pluginErrf(PluginErrorInvalid, "duplicate granted scope")
		}
		seen[scope] = true
		if err := plugincontract.ValidateScope(scope); err != nil {
			return nil, pluginErrf(PluginErrorInvalid, "invalid granted scope")
		}
		base := ""
		if strings.HasPrefix(scope, "projects:read:") {
			base = plugincontract.ScopeIssuesRead
		}
		if strings.HasPrefix(scope, "docs:read:") {
			base = plugincontract.ScopeDocsRead
		}
		if base != "" {
			named = true
			if !slices.Contains(manifestScopes, base) {
				return nil, pluginErrf(PluginErrorInvalid, "named read grants require %s in the manifest", base)
			}
		}
		if base == "" || slices.Contains(manifestScopes, scope) {
			declared = append(declared, scope)
		}
	}
	if err := requireExactScopes(manifestScopes, declared); err != nil {
		return nil, err
	}
	if named {
		member, err := s.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{UserID: userID, WorkspaceID: workspaceID})
		if err != nil || !capability.Can(member.Role, capability.PluginManage, capability.Resource{Visible: true}) {
			return nil, pluginErrf(PluginErrorForbidden, "private resource grants require an admin")
		}
	}
	return json.Marshal(grantedScopes)
}

func canonicalReadScopes(scopes []string) ([]string, error) {
	result := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		if err := plugincontract.ValidateScope(scope); err != nil {
			return nil, pluginErrf(PluginErrorInvalid, "invalid granted scope")
		}
		for _, prefix := range []string{"projects:read:", "docs:read:"} {
			if raw, ok := strings.CutPrefix(scope, prefix); ok {
				id, err := uuid.Parse(raw)
				if err != nil {
					return nil, pluginErrf(PluginErrorInvalid, "invalid grant UUID")
				}
				scope = prefix + id.String()
				break
			}
		}
		result = append(result, scope)
	}
	return result, nil
}

// Only current stored grants survive; a previously revoked ID is never inferred
// from the preview or manifest. Dropped base capabilities drop their grants.
func retainedReadGrants(manifestScopes, stored []string) []string {
	kept := []string{}
	for _, scope := range stored {
		if (strings.HasPrefix(scope, "projects:read:") && slices.Contains(manifestScopes, plugincontract.ScopeIssuesRead)) ||
			(strings.HasPrefix(scope, "docs:read:") && slices.Contains(manifestScopes, plugincontract.ScopeDocsRead)) {
			kept = append(kept, scope)
		}
	}
	return kept
}
