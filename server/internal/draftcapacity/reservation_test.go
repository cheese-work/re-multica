package draftcapacity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestConcurrentDraftAdmission(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is required")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	scope := Scope{Workspace: uuid.New(), Project: uuid.New()}
	if _, err := pool.Exec(ctx, "INSERT INTO workspace (id, name, slug) VALUES ($1, 'Draft capacity', $2)", scope.Workspace, scope.Workspace.String()); err != nil {
		t.Fatal(err)
	}
	other := Scope{Workspace: scope.Workspace, Project: uuid.New()}
	if _, err := pool.Exec(ctx, "INSERT INTO project (id, workspace_id, title) VALUES ($1, $3, 'Draft capacity'), ($2, $3, 'Other project')", scope.Project, other.Project, scope.Workspace); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {

		for _, query := range []string{
			"DELETE FROM draft_pr_reservation WHERE workspace_id = $1",
			"DELETE FROM project WHERE workspace_id = $1",
			"DELETE FROM workspace WHERE id = $1",
		} {
			if _, err := pool.Exec(context.Background(), query, scope.Workspace); err != nil {
				t.Error(err)
			}
		}
	})

	const repo = "example/shared"
	var drafts []PullRequest
	for n := int32(1); n <= 9; n++ {
		drafts = append(drafts, PullRequest{Repo: repo, Number: n})
	}
	// Duplicate issue links for one PR must consume just one slot.
	drafts = append(drafts, drafts[0])
	observed := map[uuid.UUID]int32{}
	snapshot := func(context.Context, []Pending) (Inventory, error) {
		return Inventory{ReadStarted: time.Now(), OpenDrafts: drafts, Observed: observed}, nil
	}
	store := Store{DB: pool}
	type attempt struct {
		ref    Ref
		result Result
		err    error
	}
	var attempts [2]attempt
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			a := &attempts[i]
			a.ref = Ref{Repo: repo, Head: fmt.Sprintf("example:topic-%d", i), Base: "main"}
			a.result, a.err = store.Reserve(ctx, scope, a.ref, snapshot)
		}()
	}
	close(start)
	wg.Wait()
	winner, loser := attempts[0], attempts[1]
	if errors.Is(winner.err, ErrFull) {
		winner, loser = loser, winner
	}
	if winner.err != nil || winner.result.Reservation == uuid.Nil || !errors.Is(loser.err, ErrFull) {
		t.Fatalf("want one reservation and one capacity rejection, got %+v", attempts)
	}

	otherResult, err := store.Reserve(ctx, other, Ref{Repo: repo, Head: "example:other", Base: "main"},
		func(context.Context, []Pending) (Inventory, error) {
			return Inventory{ReadStarted: time.Now()}, nil
		})
	if err != nil || otherResult.Reservation == uuid.Nil {
		t.Fatalf("another project sharing the repository: %+v, %v", otherResult, err)
	}

	if _, err := store.Reserve(ctx, scope, winner.ref, snapshot); !errors.Is(err, ErrPending) {
		t.Fatalf("uncertain create retry: %v", err)
	}
	observed[winner.result.Reservation] = 10
	drafts = append(drafts, PullRequest{Repo: repo, Number: 10})
	retry, err := store.Reserve(ctx, scope, winner.ref, snapshot)
	if err != nil || retry.ExistingPR != 10 || retry.Reservation != uuid.Nil {
		t.Fatalf("observed create retry: %+v, %v", retry, err)
	}
	if _, err := store.Reserve(ctx, scope, loser.ref, snapshot); !errors.Is(err, ErrFull) {
		t.Fatalf("confirmed draft should still consume a slot: %v", err)
	}
	drafts = drafts[:len(drafts)-1]
	stale := func(context.Context, []Pending) (Inventory, error) {
		return Inventory{ReadStarted: time.Now().Add(-time.Hour)}, nil
	}
	if _, err := store.Reserve(ctx, scope, loser.ref, stale); !errors.Is(err, ErrInventory) {
		t.Fatalf("stale inventory: %v", err)
	}
	ambiguous := errors.New("unattributed draft in shared repository")
	if _, err := store.Reserve(ctx, scope, loser.ref, func(context.Context, []Pending) (Inventory, error) {
		return Inventory{}, ambiguous
	}); !errors.Is(err, ErrInventory) || !errors.Is(err, ambiguous) {
		t.Fatalf("ambiguous inventory: %v", err)
	}
	result, err := store.Reserve(ctx, scope, loser.ref, snapshot)
	if err != nil || result.Reservation == uuid.Nil {
		t.Fatalf("draft disposed on GitHub: %+v, %v", result, err)
	}
	if err := store.ReleaseRejected(ctx, scope, result.Reservation); err != nil {
		t.Fatal(err)
	}
	retry, err = store.Reserve(ctx, scope, loser.ref, snapshot)
	if err != nil || retry.Reservation == uuid.Nil || retry.Reservation == result.Reservation {
		t.Fatalf("definitively rejected create should permit another attempt: %+v, %v", retry, err)
	}
}
