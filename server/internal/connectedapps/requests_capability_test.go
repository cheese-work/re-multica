package connectedapps

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type membershipDB struct {
	stubOverlayDB
	role string
	err  error
}

func (s *membershipDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return membershipRow{role: s.role, err: s.err}
}

type membershipRow struct {
	role string
	err  error
}

func (r membershipRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 10 {
		return errors.New("unexpected membership row shape")
	}
	role, ok := dest[3].(*string)
	if !ok {
		return errors.New("unexpected membership role column")
	}
	*role = r.role
	return nil
}

func TestAppRequestCapabilityParity(t *testing.T) {
	store := &membershipDB{}
	service := &Service{q: db.New(store)}
	ctx := context.Background()
	for _, role := range []string{"owner", "admin", "member", "guest", "", "future"} {
		store.role = role
		want := role == "owner" || role == "admin"
		if got := service.IsAdmin(ctx, pgtype.UUID{}, pgtype.UUID{}); got != want {
			t.Errorf("%s: got %v, want %v", role, got, want)
		}
	}
	store.role = "owner"
	for _, err := range []error{pgx.ErrNoRows, errors.New("lookup failed")} {
		store.err = err
		if service.IsAdmin(ctx, pgtype.UUID{}, pgtype.UUID{}) {
			t.Fatal("failed lookup admitted")
		}
	}
	store.err = nil
	if !service.IsAdmin(ctx, pgtype.UUID{}, pgtype.UUID{}) {
		t.Fatal("retry did not recover")
	}
	store.role = "guest"
	if service.IsAdmin(ctx, pgtype.UUID{}, pgtype.UUID{}) {
		t.Fatal("revoked membership cached")
	}
}
