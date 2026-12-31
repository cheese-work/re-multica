package connectedapps

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestWorkspaceStopConnectorRead(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("set DATABASE_URL to a disposable Postgres database")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testutil.DatabaseURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f := testutil.New(pool, "", "")
	slug := "stop-" + uuid.NewString()
	workspace := f.Workspace(t, "Stop connector", slug)
	upstream := newFakeService(t, connectorFixtures["sub2api"].answer)
	env := connectorFixtures["sub2api"].env(upstream.URL)
	env["MULTICA_SUB2API_WORKSPACE_ID"] = workspace
	q := db.New(pool)
	remote := newRemoteSupport(Config{
		DB: pool, Queries: q, SecretBox: passthroughSealer{},
		Connectors: ConnectorsFromEnv(func(key string) string { return env[key] }),
	}, "https://example.test")
	endpoint := connectorEndpoint + "sub2api"
	run := func() error {
		_, err := remote.upstream.CallTool(ctx, endpoint, "", "get_account_quota", nil)
		return err
	}
	verify := func() error {
		return remote.apps["sub2api"].connector.verifyRead(ctx, time.Now())
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if err := verify(); err != nil {
		t.Fatalf("verify read with Stop off: %v", err)
	}
	upstream.mu.Lock()
	initialReads := len(upstream.reads)
	upstream.mu.Unlock()
	if initialReads == 0 {
		t.Fatal("connector test never reached the upstream")
	}
	update := db.SetWorkspaceStopParams{ID: util.MustParseUUID(workspace), Stopped: true}
	revision, err := q.SetWorkspaceStop(ctx, update)
	if err != nil {
		t.Fatal(err)
	}
	if err := run(); !errors.Is(err, errConnectorStopped) {
		t.Fatalf("query with Stop on: got %v", err)
	}
	if err := verify(); !errors.Is(err, ConnectorReadFailed) {
		t.Fatalf("verify read with Stop on: got %v", err)
	}
	upstream.mu.Lock()
	reads := len(upstream.reads)
	upstream.mu.Unlock()
	if reads != initialReads {
		t.Fatalf("upstream saw %d reads with Stop on, want %d", reads, initialReads)
	}
	update.Stopped, update.StopRevision = false, revision
	if _, err := q.SetWorkspaceStop(ctx, update); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if err := verify(); err != nil {
		t.Fatalf("verify read with Stop off: %v", err)
	}
}
