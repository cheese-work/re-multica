package ghsnapshot

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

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
	query := url.Values{"state": {"all"}, "head": {head}, "base": {base}, "per_page": {"100"}}
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/pulls?" + query.Encode()
	var rows []draftRow
	if err := c.readDraftJSON(ctx, installationID, path, &rows); err != nil {
		return DraftObservation{}, err
	}
	if rows == nil || len(rows) >= snapshotPageSize {
		return DraftObservation{}, errors.New("ghsnapshot: incomplete reservation observation")
	}
	var found DraftObservation
	for _, pr := range rows {
		if !strings.HasSuffix(strings.TrimSpace(pr.Body), DraftReservationMarker(id)) {
			continue
		}
		headOwner, headRef, _ := strings.Cut(head, ":")
		prOwner, prRef, _ := strings.Cut(pr.Head.Label, ":")
		if found.Number > 0 || pr.Number <= 0 || !strings.EqualFold(prOwner, headOwner) || prRef != headRef ||
			pr.Base.Ref != base || !strings.EqualFold(pr.Base.Repo.FullName, owner+"/"+name) ||
			pr.Draft == nil || (pr.State != "open" && pr.State != "closed") {
			return DraftObservation{}, fmt.Errorf("ghsnapshot: inconsistent reservation observation for %s/%s", owner, name)
		}
		found = DraftObservation{Number: pr.Number, OpenDraft: pr.State == "open" && *pr.Draft}
	}
	return found, nil
}
