package connectedapps

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type connectorLookup struct {
	db.DBTX
	err   error
	calls int
}

func (l *connectorLookup) QueryRow(context.Context, string, ...any) pgx.Row {
	l.calls++
	return l
}

func (l *connectorLookup) Scan(...any) error { return l.err }

func TestConnectorProjectGateRefusals(t *testing.T) {
	ctx := context.Background()
	workspace := util.MustParseUUID("7d47c360-c598-49b8-8ff2-fd1fc3cfffee")
	project := util.MustParseUUID("d8f3903e-b5ca-4298-a61b-cb8692ab6bc2")
	for _, tc := range []struct {
		name     string
		readable bool
		err      error
		lookups  int
	}{
		{"no link", true, pgx.ErrNoRows, 1},
		{"lookup error", true, errors.New("lookup failed"), 1},
		{"Numbers refuses run reads", false, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := &connectorLookup{err: tc.err}
			connector := &Connector{Slug: "fixture", WorkspaceID: util.UUIDToString(workspace), RunReadable: tc.readable}
			service := &Service{q: db.New(lookup), remote: &remoteSupport{apps: map[string]RemoteApp{
				connector.Slug: {Slug: connector.Slug, connector: connector},
			}}}
			if service.connectorAvailable(ctx, workspace, project, connector.Slug) {
				t.Fatal("run must not see the connector")
			}
			if lookup.calls != tc.lookups {
				t.Fatalf("lookups = %d, want %d", lookup.calls, tc.lookups)
			}
		})
	}
}
