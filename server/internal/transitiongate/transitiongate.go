// Package transitiongate is the shared check every issue status writer runs
// before a move into a decision or acceptance status, when the workspace turns
// on settings.transition_evidence_gate (RC-343). A refusal changes nothing. It
// does not prove a deployment, a delivery class or a preview.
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

const SettingKey = "transition_evidence_gate"

// DecisionKind routes a move into a decision status. It is the caller's
// declaration, never evidence of delivery.
type DecisionKind string

const (
	DecisionGate1Design DecisionKind = "gate1_design"
	DecisionRisk        DecisionKind = "risk"
)

func ParseDecisionKind(s string) (DecisionKind, error) {
	switch k := DecisionKind(s); k {
	case "", DecisionGate1Design, DecisionRisk, "gate2_preview":
		return k, nil
	}
	return "", fmt.Errorf("decision_kind must be one of gate1_design, gate2_preview or risk, not %q", s)
}

type Settings struct {
	Enabled            bool     `json:"enabled"`
	DecisionStatuses   []string `json:"decision_statuses,omitempty"`
	AcceptanceStatuses []string `json:"acceptance_statuses,omitempty"`
}

// ParseSettings reads the gate, filling default status lists. Missing or malformed is off.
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
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&Settings{}); err != nil {
		return fmt.Errorf("%s must be an object with enabled, decision_statuses and acceptance_statuses: %v", SettingKey, err)
	}
	return nil
}

func (s Settings) Gated(status string) bool {
	return s.Enabled && (slices.Contains(s.DecisionStatuses, status) || slices.Contains(s.AcceptanceStatuses, status))
}

// Rejection is an actionable refusal; the API answers it with 422, code and hint.
type Rejection struct{ Code, Status, PullRequest, Reason, Hint string }

func (r *Rejection) Error() string {
	return fmt.Sprintf("%s refused the move to %q: %s", SettingKey, r.Status, r.Reason)
}

func reject(code, to, reason, hint string) *Rejection {
	return &Rejection{Code: code, Status: to, Reason: reason, Hint: hint}
}

// Check is the shared transition check; issueID is invalid when creating.
func Check(ctx context.Context, q *db.Queries, workspaceID, issueID pgtype.UUID, from, to string, kind DecisionKind) error {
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
			return reject("decision_kind_required", to, "a decision must declare its kind",
				"send decision_kind (CLI: --decision-kind) as gate1_design, gate2_preview or risk")
		case DecisionGate1Design, DecisionRisk:
			return nil
		}
	}
	var cands []candidate
	if issueID.Valid {
		if cands, err = candidates(ctx, q, issueID); err != nil {
			return err
		}
	}
	for _, c := range cands {
		if r := c.check(to); r != nil {
			return r
		}
	}
	if len(cands) == 0 {
		return reject("candidate_missing", to, "this move needs a linked pull request that is not closed",
			"link the candidate pull request to the issue, or declare gate1_design or risk if no build is under review")
	}
	return nil
}

// CheckBulk refuses a bulk remap into a gated status; issues must move one by one.
func CheckBulk(ctx context.Context, q *db.Queries, workspaceID pgtype.UUID, to string) error {
	ws, err := q.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("transition gate: load workspace: %w", err)
	}
	if !ParseSettings(ws.Settings).Gated(to) {
		return nil
	}
	return reject("bulk_move_refused", to, "a bulk status remap cannot move issues into a gated status",
		"map the issues to another status, then move each one so it passes the check")
}

// candidate is a linked pull request (GitHub or self-hosted): its head, the head its checks ran on, and their result.
type candidate struct{ url, head, checkedHead, rollup string }

func candidates(ctx context.Context, q *db.Queries, issueID pgtype.UUID) ([]candidate, error) {
	var out []candidate
	prs, err := q.ListPullRequestsByIssue(ctx, issueID)
	if err != nil {
		return nil, fmt.Errorf("transition gate: load pull requests: %w", err)
	}
	for _, pr := range prs {
		if pr.State != "closed" {
			out = append(out, candidate{pr.HtmlUrl, pr.HeadSha, pr.SnapshotHeadSha, pr.ChecksRollupState.String})
		}
	}
	vcs, err := q.ListVCSPullRequestsByIssue(ctx, issueID)
	if err != nil {
		return nil, fmt.Errorf("transition gate: load self-hosted pull requests: %w", err)
	}
	for _, pr := range vcs {
		if pr.State == "closed" {
			continue
		}
		// Statuses are joined on the current head: a total of zero means none reported.
		c := candidate{url: pr.HtmlUrl, head: pr.HeadSha, rollup: "SUCCESS"}
		if pr.ChecksTotal > 0 {
			c.checkedHead = pr.HeadSha
		}
		if pr.ChecksPassed != pr.ChecksTotal {
			c.rollup = "FAILURE"
		}
		out = append(out, c)
	}
	return out, nil
}

func (c candidate) check(to string) *Rejection {
	r := &Rejection{Status: to, PullRequest: c.url,
		Hint: "refresh the pull request checks after the latest push and wait for them to pass, then retry"}
	switch {
	case c.head == "" || c.checkedHead == "":
		r.Code, r.Reason = "candidate_unknown", fmt.Sprintf("%s has no checks for a known head", c.url)
	case c.checkedHead != c.head:
		r.Code, r.Reason = "candidate_stale", fmt.Sprintf("%s checks are for %.12s but its head is %.12s", c.url, c.checkedHead, c.head)
	case c.rollup != "SUCCESS":
		r.Code, r.Reason = "candidate_checks_not_green", fmt.Sprintf("%s checks on %.12s are %q, not SUCCESS", c.url, c.head, c.rollup)
	default:
		return nil
	}
	return r
}

type decisionKindKey struct{}

func WithDecisionKind(ctx context.Context, kind DecisionKind) context.Context {
	return context.WithValue(ctx, decisionKindKey{}, kind)
}

func DecisionKindFrom(ctx context.Context) DecisionKind {
	k, _ := ctx.Value(decisionKindKey{}).(DecisionKind)
	return k
}
