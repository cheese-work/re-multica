package draftcapacity

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
)

type Repository struct {
	Owner, Name  string
	Installation int64
}

func (r Repository) key() string { return strings.ToLower(r.Owner + "/" + r.Name) }

type RepositoryReader interface {
	RepositoryArchived(context.Context, int64, string, string) (bool, error)
	ListOpenDrafts(context.Context, int64, string, string) ([]ghsnapshot.OpenDraft, error)
	FindDraftReservation(context.Context, int64, string, string, string, string, string) (ghsnapshot.DraftObservation, error)
}

// ReadInventory verifies a project's live draft inventory. A reservation marker
// provides temporary attribution while the webhook creates the issue link.
func ReadInventory(ctx context.Context, github RepositoryReader, project uuid.UUID, repos []Repository, pending []Pending,
	links func(context.Context, Repository, []int32) (map[int32][]uuid.UUID, error),
) (Inventory, error) {
	out := Inventory{ReadStarted: time.Now(), Observed: make(map[uuid.UUID]int32)}
	remaining := make(map[string][]Pending)
	for _, item := range pending {
		remaining[item.Repo] = append(remaining[item.Repo], item)
	}
	for _, repo := range repos {
		archived, err := github.RepositoryArchived(ctx, repo.Installation, repo.Owner, repo.Name)
		if err != nil {
			return Inventory{}, err
		}
		items := remaining[repo.key()]
		delete(remaining, repo.key())
		if archived && len(items) == 0 {
			continue
		}
		confirmed := make(map[int32]bool)
		for _, item := range items {
			receipt, err := github.FindDraftReservation(ctx, repo.Installation, repo.Owner, repo.Name, item.Head, item.Base, item.ID.String())
			if err != nil {
				return Inventory{}, err
			}
			if receipt.Number > 0 {
				out.Observed[item.ID] = receipt.Number
				confirmed[receipt.Number] = receipt.OpenDraft
			}
		}
		if archived {
			continue
		}
		rows, err := github.ListOpenDrafts(ctx, repo.Installation, repo.Owner, repo.Name)
		if err != nil {
			return Inventory{}, err
		}
		numbers := make([]int32, 0, len(rows))
		for _, row := range rows {
			numbers = append(numbers, row.Number)
		}
		projects, err := links(ctx, repo, numbers)
		if err != nil {
			return Inventory{}, err
		}
		for _, row := range rows {
			owners := projects[row.Number]
			owner := uuid.Nil
			if _, observed := confirmed[row.Number]; observed {
				owner = project
			}
			for _, linked := range owners {
				if linked == uuid.Nil || (owner != uuid.Nil && owner != linked) {
					return Inventory{}, fmt.Errorf("%w: conflicting attribution for %s#%d", ErrInventory, repo.key(), row.Number)
				}
				owner = linked
			}
			if owner == uuid.Nil {
				return Inventory{}, fmt.Errorf("%w: unattributed draft %s#%d", ErrInventory, repo.key(), row.Number)
			}
			if owner == project {
				out.OpenDrafts = append(out.OpenDrafts, PullRequest{Repo: repo.key(), Number: row.Number})
			}
			delete(confirmed, row.Number)
		}
		// Keep a positively observed open draft even while the list catches up.
		for number, open := range confirmed {
			if open {
				out.OpenDrafts = append(out.OpenDrafts, PullRequest{Repo: repo.key(), Number: number})
			}
		}
	}
	if len(remaining) > 0 {
		return Inventory{}, fmt.Errorf("%w: repository missing for pending reservation", ErrInventory)
	}
	return out, nil
}
