package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var (
	pullRequestPath = regexp.MustCompile(`^/[^/\p{Z}\p{C}]+/[^/\p{Z}\p{C}]+/pull/[1-9][0-9]*$`)
	fullGitSHA      = regexp.MustCompile(`^(?:[[:xdigit:]]{40}|[[:xdigit:]]{64})$`)
)

type issueMetadataPointerError string

func (e issueMetadataPointerError) Error() string { return string(e) }

func validateLockedIssueMetadataWrite(ctx context.Context, q *db.Queries, issue db.Issue, key string, value json.RawMessage) error {
	// Serialize the read and the write with every metadata mutation, including
	// legacy removals and delivery updates.
	if _, err := q.LockIssueForWrite(ctx, db.LockIssueForWriteParams{ID: issue.ID, WorkspaceID: issue.WorkspaceID}); err != nil {
		return err
	}
	current, err := q.GetIssueMetadataInWorkspace(ctx, db.GetIssueMetadataInWorkspaceParams{ID: issue.ID, WorkspaceID: issue.WorkspaceID})
	if err != nil {
		return err
	}
	var candidate map[string]json.RawMessage
	if err := json.Unmarshal(current.Metadata, &candidate); err != nil {
		return fmt.Errorf("decode current issue metadata: %w", err)
	}
	candidate[key] = value
	serialized, err := json.Marshal(candidate)
	if err != nil {
		return fmt.Errorf("serialize issue metadata: %w", err)
	}
	if len(serialized) > 2048 {
		return issueMetadataPointerError("metadata exceeds 2048 serialized UTF-8 bytes; move legacy content to an attachment before removing it")
	}
	if !isIssueMetadataPointer(key, value) {
		return issueMetadataPointerError("metadata requires a valid pointer under pr_url, head_sha, base_sha, review_verdict, worker_id, reviewer_id, or tier (max 200 Unicode characters per value)")
	}
	for name, raw := range candidate {
		// Delivery routing owns this existing reserved value. Clients cannot
		// set or delete it through the metadata endpoints.
		if name != key && name != deliveryWaitKey && !isIssueMetadataPointer(name, raw) {
			return issueMetadataPointerError("clean up legacy metadata before setting pointers; read it with issue metadata list")
		}
	}
	return nil
}

func isIssueMetadataPointer(key string, raw json.RawMessage) bool {
	if key == "tier" {
		return string(raw) == "0" || string(raw) == "1" || string(raw) == "2"
	}
	var value string
	if !utf8.Valid(raw) || json.Unmarshal(raw, &value) != nil || utf8.RuneCountInString(value) > 200 {
		return false
	}
	switch key {
	case "pr_url":
		u, err := url.Parse(value)
		return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
			!u.ForceQuery && u.RawQuery == "" && !strings.Contains(value, "#") &&
			strings.IndexFunc(value, unicode.IsSpace) == -1 && path.Clean(u.Path) == u.Path &&
			!strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") && pullRequestPath.MatchString(u.Path)
	case "head_sha", "base_sha":
		return fullGitSHA.MatchString(value)
	case "review_verdict":
		return value == "PASS" || value == "CHANGES NEEDED"
	case "worker_id", "reviewer_id":
		id, err := util.ParseUUID(value)
		return err == nil && id.Bytes != [16]byte{} && strings.EqualFold(value, uuidToString(id))
	default:
		return false
	}
}
