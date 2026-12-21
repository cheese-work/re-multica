package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/runpreset"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var (
	ErrRunPresetDisabled   = errors.New("run preset reservations are not enabled for this agent")
	ErrRunPresetTask       = errors.New("task cannot reserve a run preset")
	ErrRunPresetSelector   = errors.New("selector may not reserve a run preset for this agent")
	ErrRunPresetStale      = errors.New("run preset policy changed since it was previewed")
	ErrRunPresetReserved   = errors.New("task already has a run preset")
	ErrRunPresetCanaryUsed = errors.New("eco canary already used for this cohort")
	errLaunchUnreadable    = fmt.Errorf("%w: launch_args_unreadable", runpreset.ErrLaunch)
)

// RunPresetRequest binds one queued issue task. Markers must come from
// trusted classification; Eco evidence is read from recorded outcomes, see
// RecordRunPresetOutcome. Canary needs a workspace owner or admin. Supports is the runtime catalog check; nil supports nothing.
// LaunchArgs is the codec helper that reads the agent's launch arguments.
type RunPresetRequest struct {
	LaunchArgs       func(db.Agent) ([]string, error)
	TaskID, Selector pgtype.UUID
	ExpectedPolicy   string
	Markers          []string
	Canary           bool
	Supports         func(model, effort string) string
	ExpiresAt        time.Time
}

// ReserveRunPreset locks the task and writes one immutable reservation in q's
// transaction. It needs the workspace opt-in `run_preset_reservations` and the
// agent's policy under `run_presets`. FreezeRunPreset applies it at claim.
func ReserveRunPreset(ctx context.Context, q *db.Queries, r RunPresetRequest, now time.Time) (none db.AgentTaskRunPreset, err error) {
	s, err := q.LockAgentTaskForRunPreset(ctx, r.TaskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return none, ErrRunPresetTask
	} else if err != nil {
		return none, fmt.Errorf("lock task: %w", err)
	}
	if s.Issue, err = q.LockIssueForRunPreset(ctx, s.Issue.ID); errors.Is(err, pgx.ErrNoRows) {
		return none, ErrRunPresetTask // the issue is being written; retry
	} else if err != nil {
		return none, fmt.Errorf("lock issue: %w", err)
	}
	task, agent := s.AgentTaskQueue, s.Agent
	if task.Status != "queued" || task.RuntimeID != agent.RuntimeID || !r.ExpiresAt.After(now) || agent.ArchivedAt.Valid ||
		lapsed(ctx, q, s) != "" {
		return none, ErrRunPresetTask
	}
	d, err := runPresetPolicy(ctx, q, agent)
	if err != nil {
		return none, err
	} else if d.Revision != r.ExpectedPolicy {
		return none, ErrRunPresetStale
	}
	digest, err := launchDigest(d, agent, r.LaunchArgs)
	if err != nil {
		return none, err
	}
	admin, ok, err := selectorRights(q.LockMemberForRunPreset(ctx, db.LockMemberForRunPresetParams{UserID: r.Selector, WorkspaceID: agent.WorkspaceID}))
	if err != nil {
		return none, err
	} else if !ok || !admin && r.Selector != agent.OwnerID {
		return none, ErrRunPresetSelector
	}
	eco, err := ecoEvidence(ctx, q, d, agent, r.Markers)
	if err != nil {
		return none, err
	}
	b, err := runpreset.Bind(d, uuidString(agent.WorkspaceID), uuidString(agent.ID), uuidString(agent.RuntimeID), r.Markers, eco, r.Canary && admin, r.Supports)
	if err != nil {
		return none, err
	}
	servers, _ := json.Marshal(b.Option.Servers)
	limits, _ := json.Marshal(b.Option.Limits)
	c := b.Cohort
	canary := pgtype.Text{String: c.Key(), Valid: b.Canary}
	row, err := q.CreateAgentTaskRunPreset(ctx, db.CreateAgentTaskRunPresetParams{
		TaskID: task.ID, WorkspaceID: agent.WorkspaceID, AgentID: agent.ID, IssueID: s.Issue.ID, RuntimeID: agent.RuntimeID,
		Work: string(c.Work), Tier: string(b.Option.Tier), Reason: b.Reason, PolicyRevision: d.Revision,
		PresetRevision: c.Revision, Model: b.Option.Model, Effort: b.Option.Effort, Servers: servers, Limits: limits,
		LaunchDigest: digest, CanaryCohort: canary, SelectedBy: r.Selector,
		ExpiresAt: pgtype.Timestamptz{Time: r.ExpiresAt, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := q.GetAgentTaskRunPreset(ctx, task.ID); err == nil {
			return none, ErrRunPresetReserved
		}
		return none, ErrRunPresetCanaryUsed
	}
	return row, err
}

// RunPresetState reports "active" while a task's reservation holds, queued or
// claimed but not started, or why it lapsed; pgx.ErrNoRows without one. It locks the task like ReserveRunPreset,
// and reads scope, policy and selector in one statement so that a concurrent
// commit is never seen half applied. launchArgs is the codec helper
// ReserveRunPreset received.
func RunPresetState(ctx context.Context, q *db.Queries, taskID pgtype.UUID, now time.Time, launchArgs func(db.Agent) ([]string, error)) (db.AgentTaskRunPreset, string, error) {
	row, err := q.GetAgentTaskRunPreset(ctx, taskID)
	if err != nil {
		return row, "", err
	}
	snap, err := q.GetRunPresetClaimSnapshot(ctx, taskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, "task_deleted", nil
	} else if err != nil {
		return row, "", err
	}
	row = snap.AgentTaskRunPreset
	s := db.LockAgentTaskForRunPresetRow{AgentTaskQueue: snap.AgentTaskQueue, Agent: snap.Agent, Issue: snap.Issue}
	task, why := s.AgentTaskQueue, lapsed(ctx, q, s)
	d, err := policyFromSettings(snap.WorkspaceSettings, s.Agent)
	digest, launchErr := launchDigest(d, s.Agent, launchArgs)
	role := snap.SelectorRole
	admin, member := role.String == "owner" || role.String == "admin", role.Valid
	switch {
	case err != nil && !errors.Is(err, ErrRunPresetDisabled) && !errors.Is(err, runpreset.ErrPolicy):
		return row, "", err
	case task.Status == "cancelled":
		why = "cancelled"
	// A claimed task that has not started still holds its reservation, so
	// claim can recheck it; see FreezeRunPreset.
	case task.Status != "queued" && (task.Status != "dispatched" || task.StartedAt.Valid):
		why = "task_" + task.Status
	case !now.Before(row.ExpiresAt.Time):
		why = "expired"
	case task.AgentID != row.AgentID || task.RuntimeID != row.RuntimeID:
		why = "reassigned"
	case why != "":
	case row.ScopeChangedAt.Valid:
		why = "scope_changed"
	case s.Agent.ArchivedAt.Valid:
		why = "agent_archived"
	case !member || !admin && (row.CanaryCohort.Valid || row.SelectedBy != s.Agent.OwnerID):
		why = "selector_revoked"
	case errors.Is(err, ErrRunPresetDisabled):
		why = "disabled"
	case err != nil || d.Revision != row.PolicyRevision:
		why = "policy_changed"
	case d.Tiers[runpreset.Tier(row.Tier)].Revision != row.PresetRevision:
		why = "preset_changed"
	case launchErr != nil || digest != row.LaunchDigest:
		why = "launch_changed"
	// Pending Eco also needs its cohort's current evidence, see ecoClaimState.
	case row.Tier == string(runpreset.Eco):
		why, err = ecoClaimState(ctx, q, row)
		return row, why, err
	default:
		why = "active"
	}
	return row, why, nil
}

// selectorRights reads a membership lookup: whether the user is a workspace
// owner or admin, and whether they are a member at all.
func selectorRights(m db.Member, err error) (admin, member bool, _ error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	} else if err != nil {
		return false, false, fmt.Errorf("get selector: %w", err)
	}
	return m.Role == "owner" || m.Role == "admin", true, nil
}

func lapsed(ctx context.Context, q *db.Queries, s db.LockAgentTaskForRunPresetRow) string {
	if s.Issue.AssigneeType.String != "agent" || s.Issue.AssigneeID != s.Agent.ID {
		return "reassigned"
	} else if issuestatus.IsTerminal(ctx, q, s.Issue.WorkspaceID, s.Issue.Status) {
		return "issue_closed"
	}
	return ""
}

func runPresetPolicy(ctx context.Context, q *db.Queries, agent db.Agent) (runpreset.Document, error) {
	ws, err := q.GetWorkspace(ctx, agent.WorkspaceID)
	if err != nil {
		return runpreset.Document{}, fmt.Errorf("get workspace: %w", err)
	}
	return policyFromSettings(ws.Settings, agent)
}

// policyFromSettings reads the agent's policy from workspace settings.
func policyFromSettings(settings []byte, agent db.Agent) (runpreset.Document, error) {
	var s struct {
		Enabled    bool                       `json:"run_preset_reservations"`
		RunPresets map[string]json.RawMessage `json:"run_presets"`
	}
	_ = json.Unmarshal(settings, &s)
	raw, ok := s.RunPresets[uuidString(agent.ID)]
	if !s.Enabled || !ok {
		return runpreset.Document{}, ErrRunPresetDisabled
	}
	return runpreset.DecodeDocument(raw)
}

// launchDigest checks the agent's launch arguments against the policy
// ceiling, then pins the checked sandbox and compact limit with the runtime
// and its configuration. Unreadable arguments are refused.
func launchDigest(d runpreset.Document, a db.Agent, read func(db.Agent) ([]string, error)) (string, error) {
	if read == nil {
		return "", errLaunchUnreadable
	}
	args, err := read(a)
	if err != nil {
		return "", errLaunchUnreadable
	}
	sandbox, compact, err := d.CheckLaunch(args)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(fmt.Appendf(nil, "%x|%s|%d|%s", a.RuntimeID.Bytes, sandbox, compact, a.RuntimeConfig))
	return hex.EncodeToString(h[:]), nil
}
