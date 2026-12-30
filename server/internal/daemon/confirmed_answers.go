package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ConfirmedAnswer mirrors handler.ConfirmedAnswerData.
type ConfirmedAnswer struct {
	Repo            string `json:"repo"`
	Path            string `json:"path"`
	BlobSHA         string `json:"blob_sha"`
	Answer          string `json:"answer,omitempty"`
	SourceCommentID string `json:"source_comment_id"`
}

const (
	maxConfirmedAnswers     = 5
	maxConfirmedAnswerBytes = 4 << 10
	confirmedAnswerTimeout  = 30 * time.Second
)

type blobResolver interface {
	DefaultBranchBlobs(ctx context.Context, workspaceID, url string, paths []string) (map[string]string, error)
}

// confirmedAnswersBlock renders the answers whose file still has the blob it
// had when the member answered. Anything that cannot be verified is left out
// and counted.
func (d *Daemon) confirmedAnswersBlock(ctx context.Context, task Task) string {
	if len(task.ConfirmedAnswers) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, confirmedAnswerTimeout)
	defer cancel()
	paths := map[string][]string{}
	for _, a := range task.ConfirmedAnswers {
		if a.Answer != "" {
			paths[a.Repo] = append(paths[a.Repo], a.Path)
		}
	}
	current := map[string]map[string]string{}
	if cache, ok := d.repoCache.(blobResolver); ok {
		for repo, p := range paths {
			blobs, err := cache.DefaultBranchBlobs(ctx, task.WorkspaceID, repo, p)
			if err != nil {
				d.logger.Warn("confirmed answers not verifiable", "repo", repo, "error", err)
				continue
			}
			current[repo] = blobs
		}
	}

	var b strings.Builder
	b.WriteString("# Confirmed answers\n\n")
	header := b.Len()
	// Leave room for the omission note.
	const limit = maxConfirmedAnswerBytes - 200
	const (
		withdrawn  = "revoked or edited"
		unverified = "could not verify file"
		changed    = "file changed"
		tooLarge   = "prompt size limit"
	)
	included, omitted := 0, 0
	byReason := make(map[string]int)
	for _, a := range task.ConfirmedAnswers {
		entry := fmt.Sprintf("A member answered about `%s` in %s (comment %s); the file is unchanged since:\n> %s\n\n",
			a.Path, a.Repo, a.SourceCommentID, strings.ReplaceAll(a.Answer, "\n", "\n> "))
		blob := current[a.Repo][a.Path]
		var reason string
		switch {
		case a.Answer == "":
			reason = withdrawn
		case blob == "":
			reason = unverified
		case blob != a.BlobSHA:
			reason = changed
		case included == maxConfirmedAnswers: // Newest first; older ones wait.
			continue
		case b.Len()+len(entry) > limit:
			reason = tooLarge
		default:
			b.WriteString(entry)
			included++
			continue
		}
		omitted++
		byReason[reason]++
		d.logger.Debug("confirmed answer omitted", "comment_id", a.SourceCommentID, "reason", reason)
	}
	if omitted > 0 {
		var reasons []string
		for _, reason := range []string{withdrawn, changed, unverified, tooLarge} {
			if count := byReason[reason]; count > 0 {
				reasons = append(reasons, fmt.Sprintf("%d %s", count, reason))
			}
		}
		fmt.Fprintf(&b, "%d confirmed answer(s) omitted (%s).\n\n", omitted, strings.Join(reasons, ", "))
	}
	if b.Len() == header {
		return ""
	}
	return b.String()
}
