package handler

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/capability"
	"github.com/multica-ai/multica/server/internal/integrations/channel"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	publicapiv1 "github.com/multica-ai/multica/server/pkg/publicapi/v1"
)

// Match the existing CI incident writer's project, owner, and issue title.
const mainCIProject = "079d24d1-f35b-4d06-a32f-8a6f3bd94dbf"
const mainCIOwner = "4fafa1d9-9de6-4f3f-91c5-ca09be6f7605"

// Positive values store the latest failed run number; negative values store
// the validating run number, so an out-of-order red delivery stays quiet.
const mainCIFailureKey = "main_ci_failure"

type mainCIWebhook struct {
	Action     string `json:"action"`
	Repository struct {
		Name string `json:"full_name"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Run mainCIRun `json:"workflow_run"`
}

func (h *Handler) queueMainCIIncident(ctx context.Context, body []byte) {
	var event mainCIWebhook
	if !h.PRRefresh.Enabled() || json.Unmarshal(body, &event) != nil || event.Action != "completed" ||
		event.Repository.Name != mainCIRepo || event.Installation.ID <= 0 || !event.Run.mainPush() {
		return
	}
	// GitHub's delivery deadline is shorter than the evidence collection.
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()
		if err := h.reconcileMainCIIncident(ctx, event); err != nil {
			slog.Warn("github: main CI incident not reconciled", "run_id", event.Run.ID, "attempt", event.Run.Attempt, "err", err)
		}
	}()
}

const (
	mainCIProjectMissing  = "repair_project_missing"
	mainCIConnectorDenied = "connected_user_ineligible"
)

func (h *Handler) mainCIRepairTarget(ctx context.Context, inst db.GithubInstallation, projectID pgtype.UUID) (db.Project, string, error) {
	project, err := h.Queries.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{ID: projectID, WorkspaceID: inst.WorkspaceID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && project.ArchivedAt.Valid) {
		return db.Project{}, mainCIProjectMissing, nil
	}
	if err != nil {
		return db.Project{}, "", err
	}
	member, err := h.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{UserID: inst.ConnectedByID, WorkspaceID: inst.WorkspaceID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !capability.Can(member.Role, capability.RepositoryManage, capability.Resource{Visible: true})) {
		return db.Project{}, mainCIConnectorDenied, nil
	}
	return project, "", err
}

func (h *Handler) mainCIInstallation(ctx context.Context, installationID int64, projectID pgtype.UUID) (db.GithubInstallation, db.Project, string, error) {
	installs, err := h.Queries.ListGitHubInstallationsByInstallationID(ctx, installationID)
	if err != nil {
		return db.GithubInstallation{}, db.Project{}, "", err
	}
	for _, inst := range installs {
		project, reason, err := h.mainCIRepairTarget(ctx, inst, projectID)
		if reason == mainCIProjectMissing {
			continue
		}
		return inst, project, reason, err
	}
	return db.GithubInstallation{}, db.Project{}, mainCIProjectMissing, nil
}

func (h *Handler) reconcileMainCIIncident(ctx context.Context, event mainCIWebhook) error {
	inst, project, reason, err := h.mainCIInstallation(ctx, event.Installation.ID, parseUUID(mainCIProject))
	if err != nil {
		return err
	}
	if reason != "" {
		slog.Warn("github: main CI repair is inactive", "reason", reason, "installation_id", event.Installation.ID, "run_id", event.Run.ID)
		return nil
	}
	github := newMainCIGitHub(h.PRRefresh.Client(), inst.InstallationID)
	owner, err := h.Queries.GetAgent(ctx, parseUUID(mainCIOwner))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if owner.WorkspaceID != project.WorkspaceID || owner.ArchivedAt.Valid {
		owner.ID = pgtype.UUID{}
	}
	return h.processMainCIIncident(ctx, github, event.Run, project, inst.ConnectedByID, owner.ID)
}

func (h *Handler) processMainCIIncident(ctx context.Context, github mainCIGitHub, requested mainCIRun, project db.Project, creator, assignee pgtype.UUID) error {
	var run mainCIRun
	if err := github.get(ctx, fmt.Sprintf("%s/runs/%d", mainCIAPI, requested.ID), &run); err != nil {
		return err
	}
	if !run.mainPush() || run.Number <= 0 || run.UpdatedAt.IsZero() || run.ID != requested.ID || run.Head != requested.Head || run.Attempt != requested.Attempt {
		return nil
	}
	gates, jobs, err := github.effectiveMainCIGates(ctx, run)
	if err != nil {
		return err
	}
	red := mainCIFailed(gates[mainCIGateBackend].Conclusion) || mainCIFailed(gates[mainCIGateFrontend].Conclusion)
	green := run.Conclusion == "success" && mainCIGreen(gates)
	if !red && !green {
		return nil
	}
	var failure mainCIFailure
	if red {
		failure = github.mainCIFailure(ctx, gates, jobs)
	}

	// Serialize lifecycle decisions. Read the latest validated gate state after
	// obtaining the lock, so delayed red receipts cannot follow a recovery.
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('main-ci:' || $1::uuid::text, 0))`, project.ID); err != nil {
		return err
	}
	latest, err := github.latestGreen(ctx, mainCIRun{})
	if err != nil {
		return err
	}
	if green && latest.Number < run.Number {
		latest = run
	}
	if err := h.reportMainCIRecovery(ctx, project, latest); err != nil {
		return err
	}
	if !red || latest.Number >= run.Number {
		return nil
	}
	baseline := latest
	if baseline.UpdatedAt.After(run.UpdatedAt) {
		baseline, err = github.latestGreen(ctx, run)
		if err != nil {
			return err
		}
	}
	return h.openMainCIIncident(ctx, github, project, creator, assignee, run, baseline, failure)
}

func mainCIIssueTitle(fingerprint string) string {
	digest := sha256.Sum256([]byte(fingerprint))
	return fmt.Sprintf("Main CI failure [main-ci-%x] %s", digest[:12], fingerprint)
}

func mainCINoticeID(issue pgtype.UUID, kind string, runNumber int64) pgtype.UUID {
	id := uuid.NewSHA1(uuid.UUID(issue.Bytes), []byte(fmt.Sprintf("main-ci:%s:%d", kind, runNumber)))
	return pgtype.UUID{Bytes: id, Valid: true}
}

func (h *Handler) openMainCIIncident(ctx context.Context, github mainCIGitHub, project db.Project, creator, assignee pgtype.UUID, run, baseline mainCIRun, failure mainCIFailure) error {
	pending, err := h.mainCIActiveIssue(ctx, project, run.Number)
	if err != nil || pending.run >= run.Number {
		return err
	}
	var description strings.Builder
	fmt.Fprintf(&description, "Main CI failed on [run %d, attempt %d](%s).\n\n", run.ID, run.Attempt, run.url())
	fmt.Fprintf(&description, "Failure: %s\n", escapeMarkdownInline(failure.fingerprint))
	if baseline.Head != "" {
		fmt.Fprintf(&description, "Commit range: [`%s..%s`](%s/compare/%s...%s)\n", baseline.Head[:9], run.Head[:9], mainCIWeb, baseline.Head, run.Head)
	} else {
		fmt.Fprintf(&description, "Failing commit: `%s`. No earlier validated main run was found.\n", run.Head)
	}
	if failure.jobID > 0 {
		fmt.Fprintf(&description, "[Failing job log](%s/actions/runs/%d/job/%d)\n", mainCIWeb, run.ID, failure.jobID)
	}
	prs, complete := github.mainCIMatchingPRs(ctx, failure)
	if len(prs) == 0 {
		description.WriteString("No open pull request was verified with this test failure.\n")
	} else {
		fmt.Fprintf(&description, "Open pull requests with the same verified failure: %s.\n", strings.Join(prs, ", "))
	}
	if !complete {
		description.WriteString("Some pull request job evidence was unavailable.\n")
	}
	var issue db.Issue
	if pending.id.Valid {
		var cancelled bool
		issue, cancelled, err = h.mainCIRepairIssue(ctx, project.WorkspaceID, pending.id)
		if err != nil {
			return err
		}
		if cancelled {
			workspace, err := h.Queries.GetWorkspace(ctx, project.WorkspaceID)
			if err != nil {
				return err
			}
			identifier := service.IssueIdentifier(issuePrefixForWorkspace(workspace), issue.Number)
			link := channel.IssueWebLink(cmp.Or(h.cfg.AppURL, "/"), workspace.Slug, identifier)
			fmt.Fprintf(&description, "Continues the cancelled repair issue [%s](%s).\n", identifier, link)
			issue = db.Issue{}
		}
	}
	if !issue.ID.Valid {
		result, err := h.IssueService.Create(ctx, service.IssueCreateParams{
			WorkspaceID: project.WorkspaceID, ProjectID: project.ID, Title: mainCIIssueTitle(failure.fingerprint),
			Description: pgtype.Text{String: description.String(), Valid: true},
			Status:      "todo", Priority: "urgent", CreatorType: string(publicapiv1.ActorMember), CreatorID: creator,
			AssigneeType: pgtype.Text{String: "agent", Valid: assignee.Valid}, AssigneeID: assignee,
		}, service.IssueCreateOpts{
			SuppressRun: true,
			InitialMetadata: map[string]json.RawMessage{
				mainCIFailureKey: json.RawMessage(fmt.Sprint(run.Number)),
			},
		})
		if err == nil {
			return nil
		}
		if !errors.Is(err, service.ErrActiveDuplicate) || result.DuplicateIssue == nil {
			return err
		}
		issue = *result.DuplicateIssue
		// An existing incident may already contain the exact run evidence.
		if strings.Contains(issue.Description.String, run.url()) {
			return h.setMainCIRun(ctx, issue, run.Number)
		}
	}
	if err := h.noteIssueNotice(ctx, issue, description.String(), pgtype.UUID{}, mainCINoticeID(issue.ID, "red", run.Number)); err != nil {
		return err
	}
	return h.setMainCIRun(ctx, issue, run.Number)
}

func (h *Handler) mainCIRepairIssue(ctx context.Context, workspaceID, issueID pgtype.UUID) (db.Issue, bool, error) {
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return db.Issue{}, false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	q := h.Queries.WithTx(tx)
	if _, err := q.LockIssueForWrite(ctx, db.LockIssueForWriteParams{ID: issueID, WorkspaceID: workspaceID}); err != nil {
		return db.Issue{}, false, err
	}
	issue, err := q.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: issueID, WorkspaceID: workspaceID})
	if err != nil {
		return db.Issue{}, false, err
	}
	category, err := issuestatus.CategoryWithError(ctx, q, workspaceID, issue.Status)
	if err != nil {
		return db.Issue{}, false, err
	}
	if category == issuestatus.CategoryDone {
		issue, err = q.UpdateIssueStatus(ctx, db.UpdateIssueStatusParams{ID: issueID, WorkspaceID: workspaceID, Status: issuestatus.Todo})
		if err != nil {
			return db.Issue{}, false, err
		}
		if err := tx.Commit(ctx); err != nil {
			return db.Issue{}, false, err
		}
	}
	return issue, category == issuestatus.CategoryClosed, nil
}

func (h *Handler) setMainCIRun(ctx context.Context, issue db.Issue, run int64) error {
	value, _ := json.Marshal(run)
	_, err := h.Queries.SetIssueMetadataKey(ctx, db.SetIssueMetadataKeyParams{
		ID: issue.ID, WorkspaceID: issue.WorkspaceID, Key: mainCIFailureKey, Value: value,
	})
	return err
}
