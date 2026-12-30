package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/ciguard"
	"github.com/multica-ai/multica/server/internal/transitiongate"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func milestoneNames(repo string, bases []string) []string {
	var names []string
	for _, base := range bases {
		if m := releaseCandidateBranch.FindStringSubmatch(base); m != nil {
			names = append(names, strings.ToUpper(releaseCandidateRepo.FindString(repo))+" "+m[1])
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func requireMilestone(selected, names []string, status string) error {
	if slices.Equal(selected, []string{"No release"}) || len(selected) > 0 && !slices.ContainsFunc(selected, func(s string) bool { return !slices.Contains(names, s) }) {
		return nil
	}
	return &transitiongate.Rejection{Status: status, Code: "milestone_required", Reason: "Set Milestone before starting work. Choose " + strings.Join(append(names, "No release"), ", ") + ".", Hint: "Use No release for CI or research."}
}

func (h *Handler) MilestoneRepo(ctx context.Context, ws, project pgtype.UUID) (string, string, error) {
	org := strings.ToLower(strings.TrimSpace(os.Getenv(ciguard.AppScopeOrgEnv)))
	if org == "" || !project.Valid {
		return "", "", nil
	}
	p, err := h.Queries.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{ID: project, WorkspaceID: ws})
	if err != nil || !releaseCandidateRepo.MatchString(p.Title) {
		return "", "", err
	}
	repos := h.releaseCandidateRepos(ctx, ws, org)
	if len(repos) == 0 {
		return "", "", errors.New("app scope unavailable")
	}
	if i := slices.IndexFunc(repos, func(repo string) bool { return strings.EqualFold(repo, p.Title) }); i >= 0 {
		return org, repos[i], nil
	}
	return "", "", nil
}

// Serialize option creation per workspace. Never adopt a user's property of the same name.
func (h *Handler) milestoneCatalog(ctx context.Context, ws pgtype.UUID, names []string, status string) (db.IssueProperty, error) {
	var def db.IssueProperty
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return def, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `INSERT INTO issue_property(workspace_id,name,type,description,icon,id)
 VALUES($1,'Milestone','multi_select','Release versions from linked pull requests','milestone',$2)
 ON CONFLICT (workspace_id,lower(name)) DO UPDATE SET name=issue_property.name
 WHERE issue_property.id=excluded.id AND issue_property.name=excluded.name AND issue_property.type=excluded.type AND issue_property.archived_at IS NULL RETURNING id, config`, ws, uuid.NewSHA1(uuid.UUID(ws.Bytes), []byte("issue-property:milestone"))).Scan(&def.ID, &def.Config)
	if errors.Is(err, pgx.ErrNoRows) || isUniqueViolation(err) {
		return def, &transitiongate.Rejection{Status: status, Code: "milestone_unavailable", Reason: "Ask a workspace admin to restore the original Milestone property and rename any conflicting property."}
	}
	if err != nil {
		return def, err
	}
	cfg := parsePropertyConfig(def.Config)
	n := len(cfg.Options)
	for _, name := range append(slices.Clone(names), "No release") {
		if !slices.ContainsFunc(cfg.Options, func(o PropertyOption) bool { return o.Name == name }) {
			cfg.Options = append(cfg.Options, PropertyOption{ID: uuid.NewString(), Name: name, Color: "#2563eb"})
		}
	}
	if n != len(cfg.Options) {
		def.Config, _ = json.Marshal(cfg)
		def, err = h.Queries.WithTx(tx).UpdateIssueProperty(ctx, db.UpdateIssuePropertyParams{ID: def.ID, WorkspaceID: ws, Config: def.Config})
		if err != nil {
			return def, err
		}
	}
	if err = tx.Commit(ctx); err == nil && n != len(cfg.Options) {
		h.publish(protocol.EventPropertyUpdated, uuidToString(ws), "system", "", map[string]any{"property": propertyToResponse(def, 0)})
	}
	return def, err
}

func (h *Handler) startMilestone(ctx context.Context, ws, project pgtype.UUID, properties []byte, id pgtype.UUID, status string) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	org, repo, bases, def, err := h.milestoneContext(ctx, ws, project, id, status)
	if repo == "" || err != nil {
		return err
	}
	ids, _ := parseIssueProperties(properties)[uuidToString(def.ID)].([]any)
	var selected []string
	for _, o := range parsePropertyConfig(def.Config).Options {
		if slices.Contains(ids, any(o.ID)) {
			selected = append(selected, o.Name)
		}
	}
	if requireMilestone(selected, milestoneNames(repo, bases), status) == nil {
		return nil
	}
	installs, err := h.Queries.ListGitHubInstallationsByWorkspace(ctx, ws)
	if err != nil {
		return err
	}
	var refs []struct{ Ref string }
	i := slices.IndexFunc(installs, func(inst db.GithubInstallation) bool { return strings.EqualFold(inst.AccountLogin, org) })
	if i < 0 || h.PRRefresh == nil || !h.PRRefresh.Client().Enabled() || h.PRRefresh.Client().GetFreshJSON(ctx, installs[i].InstallationID, "/repos/"+org+"/"+repo+"/git/matching-refs/heads/release/", &refs) != nil {
		return &transitiongate.Rejection{Status: status, Code: "milestone_unavailable", Reason: "Cannot list release branches. Retry or choose No release for CI or research."}
	}
	for _, r := range refs {
		bases = append(bases, strings.TrimPrefix(r.Ref, "refs/heads/"))
	}
	names := milestoneNames(repo, bases)
	if _, err = h.milestoneCatalog(ctx, ws, names, status); err != nil {
		return err
	}
	return requireMilestone(selected, names, status)
}

func (h *Handler) milestoneContext(ctx context.Context, ws, project, id pgtype.UUID, status string) (org, repo string, bases []string, def db.IssueProperty, err error) {
	org, repo, err = h.MilestoneRepo(ctx, ws, project)
	if repo == "" || err != nil {
		return
	}
	if id.Valid {
		prs, readErr := h.Queries.ListPullRequestsByIssue(ctx, id)
		if readErr != nil {
			return org, repo, nil, def, readErr
		}
		for _, pr := range prs {
			if pr.State != "closed" && strings.EqualFold(pr.RepoOwner, org) && strings.EqualFold(pr.RepoName, repo) {
				bases = append(bases, pr.BaseRef)
			}
		}
	}
	def, err = h.milestoneCatalog(ctx, ws, milestoneNames(repo, bases), status)
	return
}

func (h *Handler) syncMilestonePR(ctx context.Context, pr db.GithubPullRequest, touched map[pgtype.UUID]struct{}) {
	if !strings.EqualFold(pr.RepoOwner, os.Getenv(ciguard.AppScopeOrgEnv)) || !releaseCandidateRepo.MatchString(pr.RepoName) {
		return
	}
	ids, err := h.Queries.ListIssueIDsForPullRequest(ctx, pr.ID)
	if err != nil {
		return
	}
	for _, id := range ids {
		if _, exists := touched[id]; !exists {
			h.syncMilestone(ctx, id)
		}
	}
	for id := range touched {
		h.syncMilestone(ctx, id)
	}
}

func (h *Handler) syncMilestone(ctx context.Context, id pgtype.UUID) {
	if err := h.ApplyMilestone(ctx, id); err != nil {
		slog.Warn("sync milestone", "issue", uuidToString(id), "error", err)
	}
}

func (h *Handler) ApplyMilestone(ctx context.Context, id pgtype.UUID) error {
	issue, err := h.Queries.GetIssue(ctx, id)
	if err != nil {
		return err
	}
	_, repo, bases, def, err := h.milestoneContext(ctx, issue.WorkspaceID, issue.ProjectID, id, issue.Status)
	if repo == "" || err != nil {
		return err
	}
	names := milestoneNames(repo, bases)
	key := uuidToString(def.ID)
	var ids []string
	for _, o := range parsePropertyConfig(def.Config).Options {
		if slices.Contains(names, o.Name) {
			ids = append(ids, o.ID)
		}
	}
	if len(ids) == 0 && slices.Contains(bases, "") {
		return nil
	}
	// Only clear an unchanged value previously written by PR sync.
	var value []byte
	if len(ids) > 0 {
		value, _ = json.Marshal(ids)
	}
	err = h.DB.QueryRow(ctx, `UPDATE issue SET pr_milestone=$3::jsonb,
 properties=CASE WHEN $3 IS NULL THEN properties-$2::text ELSE jsonb_set(properties,ARRAY[$2::text],$3) END,
 revision=revision+1,updated_at=now(),last_activity_at=now()
 WHERE id=$1 AND workspace_id=$4 AND properties->$2::text IS DISTINCT FROM $3
 AND ($3 IS NOT NULL OR properties->$2::text=pr_milestone)
 RETURNING properties,revision`, id, key, value, issue.WorkspaceID).Scan(&issue.Properties, &issue.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err == nil {
		h.publish(protocol.EventIssuePropertiesChanged, uuidToString(issue.WorkspaceID), "system", "", map[string]any{"issue_id": uuidToString(id), "properties": parseIssueProperties(issue.Properties), "issue_revision": issue.Revision})
	}
	return err
}
