package draftcapacity

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/integrations/ghsnapshot"
)

type inventoryReader struct {
	open map[string][]int32
}

func (r inventoryReader) RepositoryArchived(_ context.Context, _ int64, _, repo string) (bool, error) {
	return repo == "archive", nil
}

func (r inventoryReader) ListOpenDrafts(_ context.Context, _ int64, _, repo string) ([]int32, error) {
	rows, ok := r.open[repo]
	if !ok {
		return nil, errors.New("unexpected draft listing")
	}
	return rows, nil
}

func (r inventoryReader) FindDraftReservation(_ context.Context, _ int64, _, _, _, _, _ string) (ghsnapshot.DraftObservation, error) {
	return ghsnapshot.DraftObservation{Number: 5, OpenDraft: true}, nil
}

func TestProjectInventory(t *testing.T) {
	target, other, reservation, archived := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	reader := inventoryReader{open: map[string][]int32{
		"shared": {3, 4, 5},
	}}
	read := func(projects map[int32][]uuid.UUID) (Inventory, error) {
		return ReadInventory(t.Context(), reader, target,
			[]Repository{{Owner: "example", Name: "shared", Installation: 1}, {Owner: "example", Name: "archive", Installation: 1}},
			[]Pending{
				{ID: reservation, Ref: Ref{Repo: "example/shared", Head: "example:head", Base: "main"}},
				{ID: archived, Ref: Ref{Repo: "example/archive", Head: "example:previous", Base: "main"}},
			},
			func(context.Context, Repository, []int32) (map[int32][]uuid.UUID, error) {
				return projects, nil
			})
	}
	projects := map[int32][]uuid.UUID{3: {target, target}, 4: {other}}
	got, err := read(projects)
	if err != nil || len(got.OpenDrafts) != 2 || got.Observed[reservation] != 5 || got.Observed[archived] != 0 || !got.Archived["example/archive"] {
		t.Fatalf("inventory = %+v, err = %v", got, err)
	}
	projects[5] = []uuid.UUID{other}
	if _, err := read(projects); !errors.Is(err, ErrInventory) {
		t.Fatalf("conflicting reservation ownership: %v", err)
	}
	delete(projects, 5)
	delete(projects, 4)
	if _, err := read(projects); !errors.Is(err, ErrInventory) {
		t.Fatalf("unattributed external draft: %v", err)
	}
}
