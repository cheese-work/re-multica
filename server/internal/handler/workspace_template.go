package handler

import (
	"encoding/json"
	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
	"net/http"
)

type setupManifestItem struct {
	Kind     string          `json:"kind"`
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Revision string          `json:"revision"`
	Action   string          `json:"action"`
	Reason   string          `json:"reason"`
	Fields   json.RawMessage `json:"fields"`
}
type setupManifestOmission struct {
	Field  string `json:"field"`
	Action string `json:"action"`
	Reason string `json:"reason"`
}

// InspectWorkspaceTemplate inventories explicit metadata fields only. Source
// IDs and revisions are references, never activation grants or a stored plan.
func (h *Handler) InspectWorkspaceTemplate(w http.ResponseWriter, r *http.Request) {
	manifest := h.workspaceSetupManifest(w, r)
	if manifest != nil {
		writeJSON(w, http.StatusOK, manifest)
	}
}

type setupManifest struct {
	Schema  string                  `json:"schema"`
	Source  string                  `json:"source_workspace_id"`
	Items   []setupManifestItem     `json:"items"`
	Omitted []setupManifestOmission `json:"omitted"`
}

func (h *Handler) workspaceSetupManifest(w http.ResponseWriter, r *http.Request) *setupManifest {
	source := chi.URLParam(r, "id")
	ctx := featureflag.WithEvalContext(r.Context(), featureflag.EvalContext{WorkspaceID: source, UserID: requestUserID(r)})
	if !h.FeatureFlags.IsEnabled(ctx, featureflags.WorkspaceOnboarding, false) {
		writeError(w, http.StatusNotFound, "workspace onboarding is unavailable")
		return nil
	}
	ws, ok := parseUUIDOrBadRequest(w, source, "workspace_id")
	if !ok {
		return nil
	}
	if _, ok := h.requireWorkspaceRole(w, r, source, "workspace not found", "owner"); !ok {
		return nil
	}
	hidden, ok := h.requestHiddenProjects(w, r, source)
	if !ok {
		return nil
	}
	rows, err := h.DB.Query(ctx, setupManifestSQL, ws, hidden.Param(), h.canReadSkillSetup(r, ws))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to inspect workspace")
		return nil
	}
	defer rows.Close()
	items := []setupManifestItem{}
	for rows.Next() {
		var item setupManifestItem
		if err := rows.Scan(&item.Kind, &item.ID, &item.Name, &item.Revision, &item.Fields); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to inspect workspace")
			return nil
		}
		item.Action, item.Reason = "ask", "Select explicitly; no execution or connection is copied."
		switch item.Kind {
		case "status", "workflow", "label", "project":
			item.Action, item.Reason = "copy", "Metadata only; automation and connections are excluded."
		case "agent", "squad":
			item.Action, item.Reason = "copy", "Draft metadata only; activation and bindings require a later approval."
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		writeError(w, http.StatusInternalServerError, "failed to inspect workspace")
		return nil
	}
	return &setupManifest{"workspace-setup-inspect/v1", source, items, []setupManifestOmission{
		{"docs.private", "omit", "Inspection inventories shared workspace docs only; private docs are excluded."},
		{"context.content, docs.content", "ask", "Content requires explicit selection and preview; inventory returns titles only."},
		{"repos, project.resources", "ask", "Connections and local paths are excluded; select allowed URLs separately."},
		{"skills.content, skills.config, skills.files", "ask", "Stage selected skills separately; assignment and executable hooks need approval."},
		{"agents.instructions, agents.custom_args, agents.runtime_config, runtime_bindings", "ask", "Execution settings are excluded; supply and approve them separately."},
		{"workflows.handlers, workflows.routing, statuses.auto_start, squads.members, squads.handoff", "ask", "Source execution grants and human membership are not inherited."},
		{"autopilots.config, autopilots.triggers", "ask", "Disabled drafts only after selection; enabling requires approval."},
		{"env, secrets, mcp.config", "omit", "Source values are never exported; provide new values on the web approval page."},
		{"members, roles, emails, invocation_grants", "omit", "No identities or access grants are copied."},
		{"issue_history, chats, private_dms, logs", "omit", "History and private conversations are outside setup scope."},
		{"policy, rollout, enforcement, tokens, deletes", "omit", "Inspection does not change security state or mint credentials."},
		{"unlisted_fields", "omit", "Only the explicit inventory field allowlist is returned."},
	}}
}

// A single SELECT snapshots the inventory without seeding defaults. Project
// visibility uses the same hidden set as existing read APIs.
const setupManifestSQL = `
SELECT kind, id::text, name, revision, fields FROM (
 SELECT 'workspace' kind, id, name, updated_at::text revision,
  jsonb_build_object('slug',slug,'issue_prefix',issue_prefix,'context_revision',md5(COALESCE(context,''))) fields FROM workspace WHERE id=$1
 UNION ALL
 SELECT 'status',id,name,updated_at::text,
  jsonb_build_object('key',key,'category',category,'color',color,'position',position)
 FROM issue_status WHERE workspace_id=$1 AND archived_at IS NULL
 UNION ALL
 SELECT 'workflow',id,name,updated_at::text,
  jsonb_build_object('initial_status_key',initial_status_key,'steps',COALESCE((
   SELECT jsonb_agg(jsonb_build_object('status_key',s->>'status_key') ORDER BY n)
   FROM jsonb_array_elements(steps) WITH ORDINALITY AS e(s,n)),'[]'::jsonb))
 FROM issue_workflow WHERE workspace_id=$1
 UNION ALL
 SELECT 'label',id,name,updated_at::text,jsonb_build_object('color',color,'resource_type',resource_type)
 FROM issue_label WHERE workspace_id=$1
 UNION ALL
 SELECT 'project',id,title,updated_at::text,jsonb_build_object('visibility',visibility)
 FROM project WHERE workspace_id=$1 AND archived_at IS NULL
 AND ($2::uuid[] IS NULL OR NOT(id=ANY($2::uuid[])))
 UNION ALL
 SELECT 'agent',id,name,updated_at::text,'{}'::jsonb FROM agent WHERE workspace_id=$1 AND archived_at IS NULL AND kind='user'
 UNION ALL
 SELECT 'squad',id,name,updated_at::text,'{}'::jsonb FROM squad WHERE workspace_id=$1 AND archived_at IS NULL
 UNION ALL
 SELECT 'skill',id,name,revision::text,'{}'::jsonb FROM skill WHERE workspace_id=$1 AND $3::boolean
 UNION ALL
 SELECT 'doc',id,title,revision::text,'{}'::jsonb FROM doc WHERE workspace_id=$1 AND visibility='workspace'
 UNION ALL
 SELECT 'autopilot',id,title,updated_at::text,'{}'::jsonb FROM autopilot WHERE workspace_id=$1
 AND ($2::uuid[] IS NULL OR NOT(COALESCE(project_id,'00000000-0000-0000-0000-000000000000'::uuid)=ANY($2::uuid[])))
 UNION ALL
 SELECT 'mcp_server',id,name,updated_at::text,'{}'::jsonb FROM workspace_mcp_server WHERE workspace_id=$1
) inventory ORDER BY kind,lower(name),id`
