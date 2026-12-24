package metrics

import (
	"context"
	"errors"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/testutil"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type failingDB struct {
	db.DBTX
	calls int
}

func (f *failingDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	f.calls++
	return nil, errors.New("statement timeout")
}

func TestDBTableCollectorReadsAtMostEveryFiveMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := &failingDB{}
		c := newDBTableCollector(conn)
		c.bytes.WithLabelValues("public.issue").Set(500)
		for range 3 {
			if n := testutil.CollectAndCount(c); n != 0 {
				t.Fatalf("series = %d; a failed read must not leave old sizes that look current", n)
			}
		}
		if conn.calls != 1 {
			t.Fatalf("reads = %d, want 1 inside five minutes", conn.calls)
		}
		time.Sleep(5 * time.Minute)
		testutil.CollectAndCount(c)
		if conn.calls != 2 {
			t.Fatalf("reads = %d, want 2", conn.calls)
		}
	})
}

func TestDBTableCollectorReadsPostgres(t *testing.T) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	c := newDBTableCollector(pool)
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	tables := testutil.CollectAndCount(c, "multica_db_table_size_bytes")
	if rows := testutil.CollectAndCount(c, "multica_db_table_rows"); tables == 0 || tables > 20 || rows != 2*tables {
		t.Fatalf("tables = %d, row series = %d", tables, rows)
	}
}
