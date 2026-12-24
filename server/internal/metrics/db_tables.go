package metrics

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// dbTableCollector reports the 20 largest tables. The query stats every table
// file, so it runs at most every 5 minutes; after a failed one there are no
// sizes until the next.
type dbTableCollector struct {
	db          db.DBTX
	mu          sync.Mutex
	readAt      time.Time
	bytes, rows *prometheus.GaugeVec
}

func newDBTableCollector(conn db.DBTX) *dbTableCollector {
	return &dbTableCollector{db: conn,
		bytes: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "multica_db_table_size_bytes", Help: "Size of the 20 largest tables, with indexes and TOAST."}, []string{"table"}),
		rows:  prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "multica_db_table_rows", Help: "Estimated live and dead rows of the 20 largest tables."}, []string{"table", "state"}),
	}
}

func (c *dbTableCollector) refresh() error {
	c.bytes.Reset()
	c.rows.Reset()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rows, err := c.db.Query(ctx, `SELECT schemaname || '.' || relname, COALESCE(pg_total_relation_size(relid), 0) AS bytes, n_live_tup, n_dead_tup
		FROM pg_stat_user_tables ORDER BY bytes DESC LIMIT 20`)
	if err != nil {
		return err
	}
	var table string
	var bytes, live, dead int64
	_, err = pgx.ForEachRow(rows, []any{&table, &bytes, &live, &dead}, func() error {
		c.bytes.WithLabelValues(table).Set(float64(bytes))
		c.rows.WithLabelValues(table, "live").Set(float64(live))
		c.rows.WithLabelValues(table, "dead").Set(float64(dead))
		return nil
	})
	return err
}

func (c *dbTableCollector) Describe(ch chan<- *prometheus.Desc) {
	c.bytes.Describe(ch)
	c.rows.Describe(ch)
}

func (c *dbTableCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.readAt) >= 5*time.Minute {
		c.readAt = time.Now()
		if err := c.refresh(); err != nil {
			slog.Warn("metrics: read table sizes failed", "error", err)
		}
	}
	c.bytes.Collect(ch)
	c.rows.Collect(ch)
}
