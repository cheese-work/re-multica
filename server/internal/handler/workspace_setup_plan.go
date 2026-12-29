package handler

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type setupTarget struct {
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	IssuePrefix string `json:"issue_prefix"`
}
type setupChoice struct {
	CopyContext bool        `json:"copy_context,omitempty"`
	Target      setupTarget `json:"target"`
	Selections  []string    `json:"selections"`
	Overrides   map[string]struct {
		Name string `json:"name"`
	} `json:"overrides"`
}
type setupPlanChange struct {
	SourceID  string `json:"source_id"`
	TargetID  string `json:"target_id"`
	Kind      string `json:"kind"`
	Operation string `json:"operation"`
	Before    any    `json:"before"`
	After     any    `json:"after"`
}
type setupPlanReference struct {
	SourceID    string `json:"source_id"`
	ReferenceID string `json:"reference_id"`
	TargetID    string `json:"target_id,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// PlanWorkspaceSetup returns a self-contained immutable snapshot, not an apply
// grant. Replanning always creates a fresh revision and fresh proposed IDs.
// No server-side ledger or reservation exists until the later apply slice.
func (h *Handler) PlanWorkspaceSetup(w http.ResponseWriter, r *http.Request) {
	if h.workspaceSetupManifest(w, r) == nil {
		return
	}
	var choice setupChoice
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&choice); err != nil {
		writeError(w, 400, "invalid setup choice")
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		writeError(w, 400, "expected one setup choice")
		return
	}
	plan := h.buildWorkspaceSetupPlan(w, r, choice, time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond), 400)
	if plan != nil {
		writeJSON(w, 200, plan)
	}
}

func (h *Handler) buildWorkspaceSetupPlan(w http.ResponseWriter, r *http.Request, choice setupChoice, expires time.Time, invalidCode int) *workspaceSetupPlan {
	manifest := h.workspaceSetupManifest(w, r)
	if manifest == nil {
		return nil
	}
	if strings.TrimSpace(choice.Target.Name) == "" || len(choice.Target.Name) > 200 || !workspaceSlugPattern.MatchString(choice.Target.Slug) || len(choice.Target.Slug) > 100 || isReservedSlug(choice.Target.Slug) || !issuePrefixPattern.MatchString(choice.Target.IssuePrefix) {
		writeError(w, invalidCode, "invalid target name, slug or issue prefix")
		return nil
	}
	items := map[string]setupManifestItem{}
	builtinStatusKeys := map[string]string{}
	for _, item := range manifest.Items {
		items[item.ID] = item
		if item.Kind == "workspace" {
			manifest.Source = item.ID
		}
		if item.Kind == "status" {
			var fields struct{ Key string }
			json.Unmarshal(item.Fields, &fields)
			if issuestatus.IsBuiltIn(fields.Key) {
				builtinStatusKeys[item.ID] = fields.Key
			}
		}
	}
	selected := map[string]bool{manifest.Source: true}
	for _, id := range choice.Selections {
		item, ok := items[id]
		if !ok || item.Kind == "mcp_server" {
			writeError(w, invalidCode, "stale or unavailable selection")
			return nil
		}
		selected[id] = true
	}
	for id, override := range choice.Overrides {
		if !selected[id] || id == manifest.Source || strings.TrimSpace(override.Name) == "" || len(override.Name) > 200 {
			writeError(w, invalidCode, "invalid name override")
			return nil
		}
	}
	blockers := []string{}
	var nameTaken, slugTaken bool
	err := h.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM workspace w JOIN member m ON m.workspace_id=w.id WHERE m.user_id=$3 AND lower(trim(w.name))=lower(trim($1))), EXISTS(SELECT 1 FROM workspace WHERE slug=$2)`, choice.Target.Name, choice.Target.Slug, parseUUID(requestUserID(r))).Scan(&nameTaken, &slugTaken)
	if err != nil {
		writeError(w, 500, "failed to check target availability")
		return nil
	}
	if nameTaken {
		blockers = append(blockers, "target_name_taken")
	}
	if slugTaken {
		blockers = append(blockers, "target_slug_taken")
	}
	mapping := map[string]string{}
	for id := range selected {
		mapping[id] = uuid.NewString()
	}
	diff := []setupPlanChange{}
	names := map[string]bool{}
	seededNames := map[string]string{}
	for _, key := range issuestatus.Canonical() {
		// The seeded display names are the canonical keys with spaces and title case.
		seededNames[strings.ReplaceAll(key, "_", " ")] = key
	}
	var duplicateName, reservedWorkflowName, builtinStatusRename bool
	for _, item := range manifest.Items {
		if !selected[item.ID] {
			continue
		}
		var after any
		if item.Kind == "workspace" {
			after = choice.Target
		} else {
			name := item.Name
			if override, ok := choice.Overrides[item.ID]; ok {
				name = override.Name
			}
			switch item.Kind {
			case "workflow":
				if strings.EqualFold(strings.TrimSpace(name), issueworkflow.DefaultName) {
					workflow, err := h.Queries.GetIssueWorkflow(r.Context(), db.GetIssueWorkflowParams{ID: parseUUID(item.ID), WorkspaceID: parseUUID(manifest.Source)})
					if err != nil {
						writeError(w, 500, "failed to inspect workflow")
						return nil
					}
					reservedWorkflowName = reservedWorkflowName || !workflow.IsDefault
				}
			case "status":
				key := builtinStatusKeys[item.ID]
				builtinStatusRename = builtinStatusRename || (key != "" && name != item.Name)
				if seededKey := seededNames[strings.ToLower(name)]; seededKey != "" && seededKey != key {
					duplicateName = true
				}
			}
			// These inventory kinds require unique names within their namespace.
			switch item.Kind {
			case "agent", "skill", "workflow", "label", "status":
				key := item.Kind + ":" + name
				if item.Kind == "workflow" || item.Kind == "label" || item.Kind == "status" {
					key = item.Kind + ":" + strings.ToLower(name)
				}
				if item.Kind == "label" {
					var fields struct {
						ResourceType string `json:"resource_type"`
					}
					json.Unmarshal(item.Fields, &fields)
					key += ":" + fields.ResourceType
				}
				if names[key] {
					duplicateName = true
				}
				names[key] = true
			}
			after = struct {
				Name   string          `json:"name"`
				Fields json.RawMessage `json:"fields"`
				State  string          `json:"state"`
			}{name, item.Fields, "inert_metadata"}
		}
		diff = append(diff, setupPlanChange{item.ID, mapping[item.ID], item.Kind, "create", nil, after})
	}
	if duplicateName {
		blockers = append(blockers, "duplicate_item_name")
	}
	if reservedWorkflowName {
		blockers = append(blockers, "reserved_workflow_name")
	}
	if builtinStatusRename {
		blockers = append(blockers, "builtin_status_name")
	}
	// Only typed structural edges are read. No prose substitution, execution
	// grants, human identities, environment or connection configuration is read.
	rows, err := h.DB.Query(r.Context(), setupPlanReferencesSQL, parseUUID(manifest.Source))
	if err != nil {
		writeError(w, 500, "failed to inspect dependencies")
		return nil
	}
	defer rows.Close()
	dependencies, unresolved := []setupPlanReference{}, []setupPlanReference{}
	var missingSquadLeader bool
	var rosterLabels [][3]string
	for rows.Next() {
		var ref setupPlanReference
		var requiredLeader bool
		var memberLabel string
		if err := rows.Scan(&ref.SourceID, &ref.ReferenceID, &requiredLeader, &memberLabel); err != nil {
			writeError(w, 500, "failed to inspect dependencies")
			return nil
		}
		if !selected[ref.SourceID] {
			continue
		}
		// Do not reveal identifiers of hidden or excluded entities.
		if _, visible := items[ref.ReferenceID]; !visible {
			ref.ReferenceID = ""
		}
		if target, ok := mapping[ref.ReferenceID]; ok {
			ref.TargetID = target
			dependencies = append(dependencies, ref)
			if memberLabel != "" {
				rosterLabels = append(rosterLabels, [3]string{ref.SourceID, ref.ReferenceID, memberLabel})
			}
		} else if builtinStatusKeys[ref.ReferenceID] == "" {
			missingSquadLeader = missingSquadLeader || requiredLeader
			ref.Reason = "Reference is unselected or unavailable; no source link or execution is inherited."
			unresolved = append(unresolved, ref)
		}
	}
	if rows.Err() != nil {
		writeError(w, 500, "failed to inspect dependencies")
		return nil
	}
	if len(unresolved) > 0 {
		blockers = append(blockers, "unresolved_references")
	}
	if missingSquadLeader {
		blockers = append(blockers, "squad_leader_required")
	}
	// Proposed target IDs are random display data, not snapshot inputs.
	refs := append(append([]setupPlanReference{}, dependencies...), unresolved...)
	for i := range refs {
		refs[i].TargetID = ""
	}
	snapshot := []any{manifest, choice, expires, refs, blockers}
	// Keep the existing revision when the selected roster has only empty role labels.
	if len(rosterLabels) > 0 {
		snapshot = append(snapshot, rosterLabels)
	}
	revision := setupFingerprint(snapshot)
	return &workspaceSetupPlan{"workspace-setup-plan/v1", revision, expires, manifest, choice, mapping, diff, dependencies, unresolved, blockers}

}

type workspaceSetupPlan struct {
	Schema       string               `json:"schema"`
	Revision     string               `json:"revision"`
	ExpiresAt    time.Time            `json:"expires_at"`
	Source       *setupManifest       `json:"source"`
	Choice       setupChoice          `json:"choice"`
	Mapping      map[string]string    `json:"mapping"`
	Diff         []setupPlanChange    `json:"diff"`
	Dependencies []setupPlanReference `json:"dependencies"`
	Unresolved   []setupPlanReference `json:"unresolved"`
	Blockers     []string             `json:"blockers"`
}

func setupFingerprint(v any) string {
	b, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

const setupPlanReferencesSQL = `
SELECT source_id::text, reference_id::text, COALESCE(s.leader_id=reference_id,false),
 COALESCE(sm.role,'') FROM (
 SELECT id source_id,workflow_id reference_id FROM project WHERE workspace_id=$1 AND workflow_id IS NOT NULL
 UNION
 SELECT id,lead_id FROM project WHERE workspace_id=$1 AND lead_type='agent' AND lead_id IS NOT NULL
 UNION
 SELECT id,lead_agent_id FROM project WHERE workspace_id=$1 AND lead_agent_id IS NOT NULL
 UNION
 SELECT w.id,s.id FROM issue_workflow w JOIN issue_status s ON s.workspace_id=w.workspace_id
 AND (s.key=w.initial_status_key OR EXISTS(SELECT 1 FROM jsonb_array_elements(w.steps) step WHERE step->>'status_key'=s.key))
 WHERE w.workspace_id=$1 AND s.archived_at IS NULL
 UNION
 SELECT id,leader_id FROM squad WHERE workspace_id=$1 AND archived_at IS NULL
 UNION
 SELECT s.id,m.member_id FROM squad s JOIN squad_member m ON m.squad_id=s.id
 JOIN agent a ON a.id=m.member_id AND a.workspace_id=s.workspace_id
 WHERE s.workspace_id=$1 AND s.archived_at IS NULL AND m.member_type='agent' AND a.archived_at IS NULL AND a.kind='user'
 UNION
 SELECT a.id,ask.skill_id FROM agent a JOIN agent_skill ask ON ask.agent_id=a.id
 JOIN skill ON skill.id=ask.skill_id AND skill.workspace_id=a.workspace_id WHERE a.workspace_id=$1
 UNION
 SELECT id,assignee_id FROM autopilot WHERE workspace_id=$1 AND assignee_type IN ('agent','squad') AND assignee_id IS NOT NULL
 UNION
 SELECT id,project_id FROM autopilot WHERE workspace_id=$1 AND project_id IS NOT NULL
) refs LEFT JOIN squad s ON s.id=source_id AND s.workspace_id=$1
 LEFT JOIN squad_member sm ON sm.squad_id=s.id AND sm.member_type='agent' AND sm.member_id=reference_id
ORDER BY source_id,reference_id`
