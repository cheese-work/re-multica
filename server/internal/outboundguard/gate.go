// Package outboundguard checks complete outbound text batches before delivery.
package outboundguard

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/internal/ciguard"
)

type Reason string

const (
	Revised            Reason = "revised"
	InvalidDraft       Reason = "invalid_draft"
	UnsupportedPayload Reason = "unsupported_payload"
	Unavailable        Reason = "check_unavailable"
	Secret             Reason = "secret"
	IssueKey           Reason = "issue_key"
	PrivateAddress     Reason = "private_address"
	InternalLink       Reason = "internal_link"
	InternalTerm       Reason = "internal_term"
	Meaning            Reason = "meaning"
)

const maxBatchBytes = 64 * 1024

// Target identifies an outbound destination. The server resolves these IDs
// from its channel binding before constructing a draft.
type Target struct {
	Workspace, Channel, Installation, Conversation string
	Thread, ReplyTo, EditMessage                   string
}

// Draft contains the exact text the adapter would send, after formatting and
// chunking. Callers submit all chunks together before emitting any of them.
type Draft struct {
	Target       Target
	Messages     []string
	HasMedia     bool // includes files, previews and embeds
	PrivateOwner bool // set only after the server verifies the recipient and audience
}

type Term struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// CheckedDelivery carries the target and original text after checks or owner approval.
type CheckedDelivery struct {
	draft Draft
}

func (d CheckedDelivery) Target() Target     { return d.draft.Target }
func (d CheckedDelivery) Messages() []string { return slices.Clone(d.draft.Messages) }

type Gate struct {
	// Terms loads the shared policy vocabulary and live terms for a workspace.
	Terms func(ctx context.Context, workspace string) ([]Term, error)
	// Meaning returns true only for confidently safe text. The classifier
	// receives the channel type and text; it has no workspace credentials or tools.
	Meaning func(ctx context.Context, channel string, messages []string) (bool, error)
}

// Dispatch returns a hold reason without calling deliver when any check fails.
// An adapter error is returned to the caller for delivery handling.
func (g Gate) Dispatch(ctx context.Context, draft Draft, deliver func(context.Context, CheckedDelivery) error) (Reason, error) {
	draft.Messages = slices.Clone(draft.Messages)
	if reason := g.check(ctx, draft); reason != "" {
		return reason, nil
	}
	if deliver == nil || ctx.Err() != nil {
		return Unavailable, nil
	}
	warnCause(ctx, draft.Messages)
	return "", deliver(ctx, CheckedDelivery{draft})
}

func warnCause(ctx context.Context, messages []string) {
	if notice := ciguard.CauseNotice(strings.Join(messages, "")); notice != "" {
		slog.WarnContext(ctx, notice, "guard", "cause_evidence")
	}
}

func (g Gate) check(ctx context.Context, draft Draft) Reason {
	if draft.HasMedia {
		return UnsupportedPayload
	}
	target := draft.Target
	if target.Workspace == "" || target.Channel == "" || target.Installation == "" || target.Conversation == "" || !validBatch(draft.Messages) {
		return InvalidDraft
	}
	if draft.PrivateOwner {
		return ""
	}
	if g.Terms == nil {
		return Unavailable
	}
	terms, err := g.Terms(ctx, target.Workspace)
	if err != nil {
		return Unavailable
	}
	if reason := checkText(draft.Messages, terms); reason != "" {
		return reason
	}
	if g.Meaning == nil {
		return Unavailable
	}
	clear, err := g.Meaning(ctx, target.Channel, slices.Clone(draft.Messages))
	if err != nil {
		return Unavailable
	}
	if !clear {
		return Meaning
	}
	return ""
}

func validBatch(messages []string) bool {
	if len(messages) == 0 || len(messages) > maxBatchBytes {
		return false
	}
	size := 0
	for _, message := range messages {
		size += len(message)
		if len(message) == 0 || size > maxBatchBytes || !utf8.ValidString(message) {
			return false
		}
	}
	return true
}
