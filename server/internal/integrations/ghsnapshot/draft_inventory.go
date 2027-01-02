package ghsnapshot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ListOpenDrafts reads the open PR collection through the installation. It
// returns no inventory if any page is unavailable, malformed, or repeats a PR.
func (c *Client) ListOpenDrafts(ctx context.Context, installationID int64, owner, repo string) ([]int32, error) {
	var drafts []int32
	err := c.visitDraftPulls(ctx, installationID, owner, repo, url.Values{"state": {"open"}}, func(pr draftRow) error {
		if *pr.Draft {
			drafts = append(drafts, pr.Number)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return drafts, nil
}

func (c *Client) visitDraftPulls(ctx context.Context, installationID int64, owner, repo string, query url.Values, visit func(draftRow) error) error {
	if owner == "" || repo == "" || strings.ContainsAny(owner+repo, "/\\") || owner == "." || owner == ".." || repo == "." || repo == ".." {
		return errors.New("ghsnapshot: invalid draft repository")
	}
	base := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/pulls"
	query.Set("per_page", fmt.Sprint(snapshotPageSize))
	query.Set("sort", "created")
	query.Set("direction", "asc")
	seen := make(map[int32]bool)
	for page := 1; page <= maxSnapshotContextPages; page++ {
		var batch []draftRow
		query.Set("page", fmt.Sprint(page))
		if err := c.readDraftJSON(ctx, installationID, base+"?"+query.Encode(), &batch); err != nil {
			return fmt.Errorf("ghsnapshot: read pull inventory page %d: %w", page, err)
		}
		if batch == nil || len(batch) > snapshotPageSize {
			return errors.New("ghsnapshot: malformed pull inventory page")
		}
		for _, pr := range batch {
			if pr.Number <= 0 || pr.Draft == nil || seen[pr.Number] || (pr.State != "open" && pr.State != "closed") ||
				(query.Get("state") == "open" && pr.State != "open") ||
				!strings.EqualFold(pr.Base.Repo.FullName, owner+"/"+repo) || pr.Head.Label == "" || pr.Base.Ref == "" {
				return errors.New("ghsnapshot: inconsistent pull inventory row")
			}
			seen[pr.Number] = true
			if err := visit(pr); err != nil {
				return err
			}
		}
		if len(batch) < snapshotPageSize {
			return nil
		}
	}
	return errors.New("ghsnapshot: pull inventory pagination limit reached")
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

func (c *Client) RepositoryArchived(ctx context.Context, installationID int64, owner, name string) (bool, error) {
	var row struct {
		FullName string `json:"full_name"`
		Archived *bool
	}
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
	if err := c.readDraftJSON(ctx, installationID, path, &row); err != nil {
		return false, err
	}
	if row.Archived == nil || !strings.EqualFold(row.FullName, owner+"/"+name) {
		return false, errors.New("ghsnapshot: incomplete repository archive status")
	}
	return *row.Archived, nil
}

type draftRow struct {
	Number int32
	State  string
	Draft  *bool
	Body   string
	Head   struct{ Label string }
	Base   struct {
		Ref  string
		Repo struct {
			FullName string `json:"full_name"`
		}
	}
}

type DraftObservation struct {
	Number    int32
	OpenDraft bool
}

func DraftReservationMarker(id string) string { return "<!-- multica-draft-reservation:" + id + " -->" }

// FindDraftReservation requires the marker written with the create as well as
// exact base and head refs. A same-branch external PR is insufficient proof.
func (c *Client) FindDraftReservation(ctx context.Context, installationID int64, owner, name, head, base, id string) (DraftObservation, error) {
	headOwner, headRef, _ := strings.Cut(head, ":")
	marker := DraftReservationMarker(id)
	var found DraftObservation
	query := url.Values{"state": {"all"}, "head": {head}, "base": {base}}
	err := c.visitDraftPulls(ctx, installationID, owner, name, query, func(pr draftRow) error {
		if !strings.HasSuffix(strings.TrimSpace(pr.Body), marker) {
			return nil
		}
		prOwner, prRef, _ := strings.Cut(pr.Head.Label, ":")
		if found.Number > 0 || !strings.EqualFold(prOwner, headOwner) || prRef != headRef || pr.Base.Ref != base {
			return errors.New("ghsnapshot: inconsistent reservation observation")
		}
		found = DraftObservation{Number: pr.Number, OpenDraft: pr.State == "open" && *pr.Draft}
		return nil
	})
	if err != nil {
		return DraftObservation{}, err
	}
	return found, nil
}
