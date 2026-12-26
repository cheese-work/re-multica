package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

const (
	// An agent is judged on a day with at least this much input, and alarmed
	// when less than cacheAlarmMinPercent of it was read from cache (RC-703).
	cacheAlarmMinTokens  = 5_000_000
	cacheAlarmMinPercent = 70

	cacheAlarmMetric    = "cache_hit_alarm"
	cacheAlarmInboxType = "agent_cache_alarm"
)

// ICT has no daylight saving, so a fixed zone needs no tzdata.
var cacheAlarmZone = time.FixedZone("ICT", 7*60*60)

// CacheAlarmService tells a person when an agent stops getting prompt cache
// hits. It reads the usage rollup only; no model is called.
type CacheAlarmService struct {
	Queries   *db.Queries
	TxStarter TxStarter
	Bus       *events.Bus
}

// Check judges one ICT day (only the date of day is read) and returns how many
// agents it reported. One agent's failure does not stop the others, and a
// repeated call reports nothing twice.
func (s *CacheAlarmService) Check(ctx context.Context, day time.Time) (int, error) {
	since := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, cacheAlarmZone)
	until := pgtype.Timestamptz{Time: since.AddDate(0, 0, 1), Valid: true}
	rows, err := s.Queries.ListCacheAlarmUsage(ctx, db.ListCacheAlarmUsageParams{
		Since: pgtype.Timestamptz{Time: since, Valid: true}, Until: until, MinTokens: cacheAlarmMinTokens,
	})
	if err != nil {
		return 0, fmt.Errorf("list cache alarm usage: %w", err)
	}
	reported := 0
	var failed []error
	for _, row := range rows {
		if row.CachedTokens*100 >= row.InputTokens*cacheAlarmMinPercent {
			continue
		}
		open, err := s.Queries.CacheAlarmDropIsOpen(ctx, db.CacheAlarmDropIsOpenParams{
			WorkspaceID: row.WorkspaceID, Metric: cacheAlarmMetric, AgentID: row.AgentID,
			Until: until, MinTokens: cacheAlarmMinTokens, MinPercent: cacheAlarmMinPercent,
		})
		if err == nil && !open {
			err = s.report(ctx, since, row)
			if err == nil {
				reported++
			}
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("cache alarm for agent %s: %w", util.UUIDToString(row.AgentID), err))
		}
	}
	return reported, errors.Join(failed...)
}

// report writes the messages and remembers the drop in one transaction, so a
// retry neither loses nor repeats a message.
func (s *CacheAlarmService) report(ctx context.Context, day time.Time, row db.ListCacheAlarmUsageRow) error {
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := s.Queries.WithTx(tx)

	recipients, err := q.ListCacheAlarmRecipients(ctx, db.ListCacheAlarmRecipientsParams{
		WorkspaceID: row.WorkspaceID, AgentOwnerID: row.OwnerID,
	})
	if err != nil {
		return err
	}
	percent := 100 * float64(row.CachedTokens) / float64(row.InputTokens)
	date := day.Format(time.DateOnly)
	details, err := json.Marshal(map[string]string{
		"agent_id":    util.UUIDToString(row.AgentID),
		"day":         date,
		"hit_percent": fmt.Sprintf("%.1f", percent),
	})
	if err != nil {
		return err
	}
	body := fmt.Sprintf("Only %.1f%% of %.1fM input tokens were read from cache on %s (alarm below %d%%).",
		percent, float64(row.InputTokens)/1e6, date, cacheAlarmMinPercent)
	var pending inbox.Deferred
	for _, recipient := range recipients {
		if _, _, err := inbox.Deliver(ctx, q, &pending, inbox.Notification{Params: db.CreateInboxItemParams{
			ID: dbid.NewV7(), WorkspaceID: row.WorkspaceID,
			RecipientType: "member", RecipientID: recipient,
			Type: cacheAlarmInboxType, Severity: "attention",
			Title:     row.AgentName + " is missing the prompt cache",
			Body:      pgtype.Text{String: body, Valid: true},
			ActorType: pgtype.Text{String: "system", Valid: true},
			Details:   details,
		}}); err != nil {
			return err
		}
	}
	if err := q.UpsertMetricPoint(ctx, db.UpsertMetricPointParams{
		WorkspaceID: row.WorkspaceID, Metric: cacheAlarmMetric,
		ScopeType: "agent", ScopeID: util.UUIDToString(row.AgentID),
		At:     pgtype.Date{Time: time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC), Valid: true},
		Value:  pgtype.Float8{Float64: percent / 100, Valid: true},
		Source: "cache-alarm",
	}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	pending.Flush(s.Bus)
	return nil
}
