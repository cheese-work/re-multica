// Package transitiongate is the one server check every issue status writer
// runs before it moves an issue into a decision or acceptance status, when the
// workspace turns on settings.transition_evidence_gate (RC-343). A decision
// declares its kind; a Gate 2 decision or an acceptance needs every linked pull
// request to carry a passing checks snapshot taken on its current head. Writers
// call Check before they write, so a refusal changes nothing. It does not prove
// a deployment, a delivery class or a preview, and does not check acceptance of
// an issue with no linked pull request.
package transitiongate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// SettingKey is the workspace setting that turns the gate on.
const SettingKey = "transition_evidence_gate"

// DecisionKind routes the check for a move into a decision status. It is the
// caller's declaration, never evidence of delivery.
type DecisionKind string

const (
	DecisionGate1Design  DecisionKind = "gate1_design"
	DecisionGate2Preview DecisionKind = "gate2_preview"
	DecisionRisk         DecisionKind = "risk"
)

// ParseDecisionKind accepts "" (none declared) or one of the known kinds.
func ParseDecisionKind(s string) (DecisionKind, error) {
	switch k := DecisionKind(s); k {
	case "", DecisionGate1Design, DecisionGate2Preview, DecisionRisk:
		return k, nil
	}
	return "", fmt.Errorf("decision_kind must be one of gate1_design, gate2_preview or risk, not %q", s)
}

// Settings is the parsed workspace setting.
type Settings struct {
	Enabled            bool     `json:"enabled"`
	DecisionStatuses   []string `json:"decision_statuses,omitempty"`
	AcceptanceStatuses []string `json:"acceptance_statuses,omitempty"`
}

// ParseSettings reads the gate from workspace settings, filling default status
// lists. A missing or malformed setting is off.
func ParseSettings(raw []byte) Settings {
	var all struct {
		Gate *Settings `json:"transition_evidence_gate"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &all) != nil || all.Gate == nil {
		return Settings{}
	}
	s := *all.Gate
	if len(s.DecisionStatuses) == 0 {
		s.DecisionStatuses = []string{"cheese_decision"}
	}
	if len(s.AcceptanceStatuses) == 0 {
		s.AcceptanceStatuses = []string{"pilot_accept", "done"}
	}
	return s
}

// ValidateSetting rejects a malformed written value so a typo cannot leave the gate off.
func ValidateSetting(value any) error {
	raw, _ := json.Marshal(value)
	var s Settings
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return fmt.Errorf("%s must be an object with enabled, decision_statuses and acceptance_statuses: %v", SettingKey, err)
	}
	return nil
}

// Gated reports whether the gate is on and checks moves into status.
func (s Settings) Gated(status string) bool {
	return s.Enabled && (slices.Contains(s.DecisionStatuses, status) || slices.Contains(s.AcceptanceStatuses, status))
}

// Rejection is an actionable refusal; the API answers it with 422, code and hint.
type Rejection struct{ Code, Status, PullRequest, Reason, Hint string }

func (r *Rejection) Error() string {
	return fmt.Sprintf("%s refused the move to %q: %s", SettingKey, r.Status, r.Reason)
}

// Querier is what Check reads; *db.Queries satisfies it.
type Querier interface {
	GetWorkspace(ctx context.Context, id pgtype.UUID) (db.Workspace, error)
	ListPullRequestsByIssue(ctx context.Context, issueID pgtype.UUID) ([]db.ListPullRequestsByIssueRow, error)
}

// Check is the shared transition check. issueID is invalid for an issue being
// created. Keeping the current status is never checked.
func Check(ctx context.Context, q Querier, workspaceID, issueID pgtype.UUID, from, to string, kind DecisionKind) error {
	if from == to {
		return nil
	}
	ws, err := q.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("transition gate: load workspace: %w", err)
	}
	s := ParseSettings(ws.Settings)
	if !s.Gated(to) {
		return nil
	}
	if slices.Contains(s.DecisionStatuses, to) {
		switch kind {
		case "":
			return &Rejection{Code: "decision_kind_required", Status: to,
				Reason: "a decision must declare its kind",
				Hint:   "send decision_kind (CLI: --decision-kind) as gate1_design, gate2_preview or risk"}
		case DecisionGate1Design, DecisionRisk:
			// Pre-implementation decisions need no pull request.
			return nil
		}
	}
	var prs []db.ListPullRequestsByIssueRow
	if issueID.Valid {
		if prs, err = q.ListPullRequestsByIssue(ctx, issueID); err != nil {
			return fmt.Errorf("transition gate: load pull requests: %w", err)
		}
	}
	candidates := 0
	for _, pr := range prs {
		if pr.State == "closed" {
			continue // abandoned, not a candidate
		}
		candidates++
		if r := checkCandidate(pr, to); r != nil {
			return r
		}
	}
	if candidates == 0 && kind == DecisionGate2Preview {
		return &Rejection{Code: "candidate_missing", Status: to,
			Reason: "a Gate 2 preview decision needs a linked pull request for the candidate",
			Hint:   "link the candidate pull request to the issue, or declare gate1_design or risk if no build is under review"}
	}
	return nil
}

// CheckBulk refuses a bulk remap into a gated status; issues must move one by one.
func CheckBulk(ctx context.Context, q Querier, workspaceID pgtype.UUID, to string) error {
	ws, err := q.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("transition gate: load workspace: %w", err)
	}
	if !ParseSettings(ws.Settings).Gated(to) {
		return nil
	}
	return &Rejection{Code: "bulk_move_refused", Status: to,
		Reason: "a bulk status remap cannot move issues into a gated status",
		Hint:   "map the issues to another status, then move each one so it passes the check"}
}

func checkCandidate(pr db.ListPullRequestsByIssueRow, to string) *Rejection {
	r := &Rejection{Status: to, PullRequest: pr.HtmlUrl,
		Hint: "refresh the pull request snapshot after the latest push and wait for its checks to pass, then retry"}
	switch {
	case pr.HeadSha == "" || pr.SnapshotHeadSha == "":
		r.Code, r.Reason = "candidate_unknown", fmt.Sprintf("%s has no checks snapshot for a known head", pr.HtmlUrl)
	case pr.SnapshotHeadSha != pr.HeadSha:
		r.Code, r.Reason = "candidate_stale", fmt.Sprintf("%s checks are for %.12s but its head is %.12s", pr.HtmlUrl, pr.SnapshotHeadSha, pr.HeadSha)
	case pr.ChecksRollupState.String != "SUCCESS":
		r.Code, r.Reason = "candidate_checks_not_green", fmt.Sprintf("%s checks on %.12s are %q, not SUCCESS", pr.HtmlUrl, pr.HeadSha, pr.ChecksRollupState.String)
	default:
		return nil
	}
	return r
}

type decisionKindKey struct{}

// WithDecisionKind carries a request's declared kind; automation declares none.
func WithDecisionKind(ctx context.Context, kind DecisionKind) context.Context {
	return context.WithValue(ctx, decisionKindKey{}, kind)
}

// DecisionKindFrom returns the kind the request declared, or "".
func DecisionKindFrom(ctx context.Context) DecisionKind {
	k, _ := ctx.Value(decisionKindKey{}).(DecisionKind)
	return k
}
