// Package transitiongate checks moves into decision or acceptance statuses when
// settings.transition_evidence_gate is on (RC-343). Acceptance of merged pull
// requests needs their deployment (RC-342); preview decisions need current records.
package transitiongate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const SettingKey = "transition_evidence_gate"

// DecisionKind is the caller's declared route into a decision status, never delivery proof.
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
	Repository         string   `json:"repository,omitempty"`
	DecisionStatuses   []string `json:"decision_statuses,omitempty"`
	AcceptanceStatuses []string `json:"acceptance_statuses,omitempty"`
}

var repositoryPattern = regexp.MustCompile(`^[a-zA-Z0-9-]{1,39}/[a-zA-Z0-9._-]{1,100}$`)

// Switch updates only activation and scope, preserving the status lists.
type Switch struct {
	Enabled    bool   `json:"enabled"`
	Repository string `json:"repository,omitempty"`
}

func (s Switch) Validate() error {
	if (s.Enabled || s.Repository != "") && !repositoryPattern.MatchString(s.Repository) {
		return fmt.Errorf("%s repository must be a GitHub owner/repo", SettingKey)
	}
	return nil
}

func (s Settings) MatchesRepository(owner, repo string) bool {
	return s.Repository == "" || strings.EqualFold(s.Repository, owner+"/"+repo)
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
	var s Settings
	if err := dec.Decode(&s); err != nil {
		return fmt.Errorf("%s must be an object with enabled, repository, decision_statuses and acceptance_statuses: %v", SettingKey, err)
	}
	return (Switch{Repository: s.Repository}).Validate()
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
	// A decision is about a candidate under review; acceptance is about what
	// merged and, for GitHub, reached its users.
	accepting := !slices.Contains(s.DecisionStatuses, to)
	var linked, merged bool
	if accepting {
		if linked, merged, err = checkAccepted(ctx, q, issueID, to, s); err != nil {
			return err
		}
		if s.Repository != "" {
			if linked && !merged {
				return missingCandidate(to)
			}
			return nil
		}
	}
	cands, haveLink, outsideScope, err := candidates(ctx, q, issueID, !accepting, s)
	if err != nil {
		return err
	}
	if outsideScope {
		return nil
	}
	for _, c := range cands {
		if r := c.check(to); r != nil {
			return r
		}
	}
	if len(cands) == 0 && !merged {
		if accepting && !linked && !haveLink {
			return nil
		}
		return missingCandidate(to)
	}
	if !accepting && kind == "gate2_preview" {
		return checkPreview(ctx, q, workspaceID, issueID, to, cands)
	}
	return nil
}

func missingCandidate(to string) error {
	return reject("candidate_missing", to, "this move needs a linked pull request that is not closed",
		"link the candidate pull request to the issue, or declare gate1_design or risk if no build is under review")
}

// checkAccepted refuses acceptance while a linked GitHub pull request is
// unmerged or its change is not yet where its delivery class needs it. It reads
// only what the server stored; closed pull requests do not count.
func checkAccepted(ctx context.Context, q *db.Queries, issueID pgtype.UUID, to string, s Settings) (linked, merged bool, err error) {
	prs, err := q.ListAcceptancePullRequests(ctx, issueID)
	if err != nil {
		return false, false, fmt.Errorf("transition gate: load pull requests: %w", err)
	}
	for _, pr := range prs {
		if !s.MatchesRepository(pr.RepoOwner, pr.RepoName) {
			continue
		}
		linked = true
		if pr.State == "closed" {
			continue
		}
		r := &Rejection{Status: to, PullRequest: pr.HtmlUrl}
		switch {
		case pr.State != "merged":
			r.Code, r.Reason = "pull_request_not_merged", fmt.Sprintf("%s is not merged", pr.HtmlUrl)
			r.Hint = "merge the pull request, then retry; unlink it if it is not part of this delivery"
		case pr.DeliveryClass == ghsnapshot.DeliveryNone:
		case pr.DeliveryClass != ghsnapshot.DeliveryPipeline && pr.DeliveryClass != ghsnapshot.DeliveryLive:
			r.Code, r.Reason = "delivery_class_unknown", fmt.Sprintf("%s has no delivery class, so what it still needs is unknown", pr.HtmlUrl)
			r.Hint = "check the default branch has a readable .multica/delivery.toml and the GitHub App can read it; the server retries hourly (reopen the issue first if it is done or cancelled); unlink it if it is not part of this delivery"
		case pr.LiveSha != "" && pr.CheckedSha != pr.LiveSha:
			r.Code, r.Reason = "deployment_check_pending", fmt.Sprintf("%s is not yet checked against the current live deployment %.12s", pr.HtmlUrl, pr.LiveSha)
			r.Hint = "wait about a minute for the deployment check, then retry; reopen the issue first if it is done or cancelled"
		case pr.LiveSha == "" || !pr.Included:
			r.Code, r.Reason = "merge_not_deployed", fmt.Sprintf("%s is a %s change that is not in the current live deployment", pr.HtmlUrl, pr.DeliveryClass)
			r.Hint = "deploy the merge to live (or record that deployment), then retry"
		}
		if r.Code != "" {
			return false, false, r
		}
		merged = true
	}
	return linked, merged, nil
}

// CheckBulk refuses a bulk remap into a gated status; issues must move one by one.
func CheckBulk(ctx context.Context, q *db.Queries, workspaceID pgtype.UUID, projects []pgtype.UUID, from, to string) error {
	ws, err := q.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("transition gate: load workspace: %w", err)
	}
	s := ParseSettings(ws.Settings)
	if !s.Gated(to) {
		return nil
	}
	if s.Repository != "" && !slices.Contains(s.DecisionStatuses, to) {
		affected, err := q.HasScopedAcceptanceRemap(ctx, db.HasScopedAcceptanceRemapParams{
			WorkspaceID: workspaceID, ProjectIds: projects, FromStatus: from, Repository: s.Repository,
		})
		if err != nil || !affected {
			return err
		}
	}
	return reject("bulk_move_refused", to, "a bulk status remap cannot move issues into a gated status",
		"map the issues to another status, then move each one so it passes the check")
}

// candidate is a linked pull request (GitHub or self-hosted): its head, the head its checks ran on, and their result.
type candidate struct {
	url, head, checkedHead, rollup string
	id                             pgtype.UUID
	open                           bool
}

// candidates lists the self-hosted candidates and, with github, the GitHub ones.
func candidates(ctx context.Context, q *db.Queries, issueID pgtype.UUID, github bool, s Settings) (out []candidate, linked, outsideScope bool, err error) {
	if github {
		prs, err := q.ListPullRequestsByIssue(ctx, issueID)
		if err != nil {
			return nil, false, false, fmt.Errorf("transition gate: load pull requests: %w", err)
		}
		for _, pr := range prs {
			if !s.MatchesRepository(pr.RepoOwner, pr.RepoName) {
				outsideScope = true
				continue
			}
			linked = true
			if pr.State != "closed" {
				out = append(out, candidate{url: pr.HtmlUrl, head: pr.HeadSha, checkedHead: pr.SnapshotHeadSha, rollup: pr.ChecksRollupState.String, id: pr.ID, open: pr.State == "open" || pr.State == "draft"})
			}
		}
	}
	if s.Repository != "" && (linked || outsideScope) {
		return out, linked, !linked, nil
	}
	vcs, err := q.ListVCSPullRequestsByIssue(ctx, issueID)
	if err != nil {
		return nil, false, false, fmt.Errorf("transition gate: load self-hosted pull requests: %w", err)
	}
	if s.Repository != "" {
		return nil, false, len(vcs) > 0, nil
	}
	for _, pr := range vcs {
		if pr.State == "closed" {
			continue
		}
		// Statuses are joined on the current head: a total of zero means none reported.
		c := candidate{url: pr.HtmlUrl, head: pr.HeadSha, rollup: "SUCCESS", id: pr.ID, open: pr.State == "open" || pr.State == "draft"}
		if pr.ChecksTotal > 0 {
			c.checkedHead = pr.HeadSha
		}
		if pr.ChecksPassed != pr.ChecksTotal {
			c.rollup = "FAILURE"
		}
		out = append(out, c)
	}
	return out, linked || len(vcs) > 0, false, nil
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
