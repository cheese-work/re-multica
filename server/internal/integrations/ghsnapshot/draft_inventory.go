package ghsnapshot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// OpenDraft identifies a draft by its number within the base repository.
// Head contains GitHub's owner-qualified ref and Base contains the base ref.
type OpenDraft struct {
	Number int32
	Head   string
	Base   string
}

// ListOpenDrafts reads the open PR collection through the installation. It
// returns no inventory if any page is unavailable, malformed, or repeats a PR.
func (c *Client) ListOpenDrafts(ctx context.Context, installationID int64, owner, repo string) ([]OpenDraft, error) {
	if !c.Enabled() || installationID <= 0 || owner == "" || repo == "" ||
		strings.ContainsAny(owner+repo, "/\\") || owner == "." || owner == ".." || repo == "." || repo == ".." {
		return nil, errors.New("ghsnapshot: draft inventory requires a GitHub installation and repository")
	}
	repository := owner + "/" + repo
	basePath := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/pulls"
	drafts := make([]OpenDraft, 0)
	seen := make(map[int32]bool)
	for page := 1; page <= maxSnapshotContextPages; page++ {
		var rows []struct {
			Number int32
			State  string
			Draft  *bool
			Head   struct{ Label string }
			Base   struct {
				Ref  string
				Repo struct {
					FullName string `json:"full_name"`
				}
			}
		}
		query := fmt.Sprintf("%s?state=open&sort=created&direction=asc&per_page=%d&page=%d", basePath, snapshotPageSize, page)
		if err := c.readDraftJSON(ctx, installationID, query, &rows); err != nil {
			return nil, fmt.Errorf("ghsnapshot: read draft inventory page %d: %w", page, err)
		}
		if rows == nil || len(rows) > snapshotPageSize {
			return nil, errors.New("ghsnapshot: malformed draft inventory page")
		}
		for _, pr := range rows {
			if pr.Number <= 0 || pr.State != "open" || pr.Draft == nil ||
				!strings.EqualFold(pr.Base.Repo.FullName, repository) || seen[pr.Number] {
				return nil, errors.New("ghsnapshot: inconsistent draft inventory row")
			}
			seen[pr.Number] = true
			if *pr.Draft {
				if pr.Head.Label == "" || pr.Base.Ref == "" {
					return nil, errors.New("ghsnapshot: draft inventory row has missing refs")
				}
				drafts = append(drafts, OpenDraft{Number: pr.Number, Head: pr.Head.Label, Base: pr.Base.Ref})
			}
		}
		if len(rows) < snapshotPageSize {
			return drafts, nil
		}
	}
	return nil, errors.New("ghsnapshot: draft inventory pagination limit reached")
}

func (c *Client) readDraftJSON(ctx context.Context, installationID int64, path string, out any) error {
	if !c.Enabled() || installationID <= 0 {
		return errors.New("ghsnapshot: draft inventory requires a GitHub installation")
	}
	if wait := c.readPause(installationID, 1); wait > 0 {
		c.countCaller(installationID, http.MethodGet, path, CallerStat{Shed: 1})
		return &RateLimitError{RetryAfter: wait, Shed: true}
	}
	return c.GetFreshJSON(ctx, installationID, path, out)
}
