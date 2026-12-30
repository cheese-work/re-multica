package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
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

func requireMilestone(selected, names []string) error {
	if slices.Equal(selected, []string{"No release"}) || len(selected) > 0 && !slices.ContainsFunc(selected, func(s string) bool { return !slices.Contains(names, s) }) {
		return nil
	}
	return &transitiongate.Rejection{Code: "milestone_required", Status: "in_progress", Reason: "Set Milestone before starting work. Choose " + strings.Join(append(names, "No release"), ", ") + ".", Hint: "Use No release for CI or research."}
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
		return "", "", fmt.Errorf("app scope unavailable")
	}
	for _, repo := range repos {
		if strings.EqualFold(repo, p.Title) {
			return org, repo, nil
		}
	}
	return "", "", nil
}

// Serialize option creation per workspace. Never adopt a user's property of the same name.
func (h *Handler) milestoneCatalog(ctx context.Context, ws pgtype.UUID, names []string) (db.IssueProperty, error) {
	var def db.IssueProperty
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return def, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `INSERT INTO issue_property(workspace_id,name,type,description,icon)
 VALUES($1,'Milestone','multi_select','Release versions from linked pull requests','milestone')
 ON CONFLICT (workspace_id,lower(name)) DO UPDATE SET name=issue_property.name
 WHERE issue_property.description=excluded.description AND issue_property.type=excluded.type AND issue_property.archived_at IS NULL RETURNING id, config`, ws).Scan(&def.ID, &def.Config)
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

func (h *Handler) startMilestone(ctx context.Context, ws, project pgtype.UUID, properties []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	org, repo, err := h.MilestoneRepo(ctx, ws, project)
	if repo == "" {
		return err
	}
	installs, err := h.Queries.ListGitHubInstallationsByWorkspace(ctx, ws)
	if err != nil {
		return err
	}
	var refs []struct{ Ref string }
	var bases []string
	i := slices.IndexFunc(installs, func(inst db.GithubInstallation) bool { return strings.EqualFold(inst.AccountLogin, org) })
	if i < 0 || h.PRRefresh == nil || !h.PRRefresh.Client().Enabled() {
		return fmt.Errorf("milestone branch lookup unavailable")
	}
	err = h.PRRefresh.Client().GetFreshJSON(ctx, installs[i].InstallationID, "/repos/"+org+"/"+repo+"/git/matching-refs/heads/release/", &refs)
	if err != nil {
		return err
	}
	for _, r := range refs {
		bases = append(bases, strings.TrimPrefix(r.Ref, "refs/heads/"))
	}
	names := milestoneNames(repo, bases)
	def, err := h.milestoneCatalog(ctx, ws, names)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(parseIssueProperties(properties)[uuidToString(def.ID)])
	var ids, selected []string
	if json.Unmarshal(raw, &ids) == nil {
		for _, o := range parsePropertyConfig(def.Config).Options {
			if slices.Contains(ids, o.ID) {
				selected = append(selected, o.Name)
			}
		}
	}
	return requireMilestone(selected, names)
}

func (h *Handler) syncMilestonePR(ctx context.Context, pr db.GithubPullRequest, touched map[pgtype.UUID]struct{}) {
	if !strings.EqualFold(pr.RepoOwner, os.Getenv(ciguard.AppScopeOrgEnv)) || !releaseCandidateRepo.MatchString(pr.RepoName) {
		return
	}
	ids, err := h.Queries.ListIssueIDsForPullRequest(ctx, pr.ID)
	if err != nil {
		return
	}
	for id := range touched {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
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
	org, repo, err := h.MilestoneRepo(ctx, issue.WorkspaceID, issue.ProjectID)
	if repo == "" {
		return err
	}
	prs, err := h.Queries.ListPullRequestsByIssue(ctx, id)
	if err != nil {
		return err
	}
	var bases []string
	for _, pr := range prs {
		if strings.EqualFold(pr.RepoOwner, org) && strings.EqualFold(pr.RepoName, repo) {
			bases = append(bases, pr.BaseRef)
		}
	}
	names := milestoneNames(repo, bases)
	def, err := h.milestoneCatalog(ctx, issue.WorkspaceID, names)
	if err != nil {
		return err
	}
	key := uuidToString(def.ID)
	current, _ := parseIssueProperties(issue.Properties)[key].([]any)
	var ids []string
	for _, o := range parsePropertyConfig(def.Config).Options {
		if len(names) == 0 && o.Name == "No release" && slices.Contains(current, any(o.ID)) {
			return nil
		}
		if slices.Contains(names, o.Name) {
			ids = append(ids, o.ID)
		}
	}
	var updated db.Issue
	if len(ids) == 0 {
		if len(current) == 0 {
			return nil
		}
		updated, err = h.Queries.DeleteIssuePropertyValue(ctx, db.DeleteIssuePropertyValueParams{ID: id, WorkspaceID: issue.WorkspaceID, Key: key})
	} else {
		value, _ := json.Marshal(ids)
		updated, err = h.Queries.SetIssuePropertyValue(ctx, db.SetIssuePropertyValueParams{ID: id, WorkspaceID: issue.WorkspaceID, Key: key, Value: value})
	}
	if err == nil && updated.Revision != issue.Revision {
		h.publish(protocol.EventIssuePropertiesChanged, uuidToString(issue.WorkspaceID), "system", "", map[string]any{"issue_id": uuidToString(id), "properties": parseIssueProperties(updated.Properties), "issue_revision": updated.Revision})
	}
	return err
}
