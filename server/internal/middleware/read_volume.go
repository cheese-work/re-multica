package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/redis/go-redis/v9"
)

const (
	readVolumeWindow           = 5 * time.Minute
	readVolumeTTL              = 7 * 24 * time.Hour
	readVolumeMinBytes         = 16 << 20
	readVolumeAbsoluteBytes    = 200 << 20
	readVolumeMinReads         = 12
	readVolumeBaselineMultiple = 8
	readVolumeTimeout          = 40 * time.Millisecond
)

// ReadVolumeMonitor observes successful reads across credentials for the same
// user. It shares the API limiter's Redis pool and never rejects a request.
type ReadVolumeMonitor struct {
	redis redis.UniversalClient
	now   func() time.Time
}

func NewReadVolumeMonitor(rdb redis.UniversalClient) *ReadVolumeMonitor {
	if rdb == nil {
		return nil
	}
	return &ReadVolumeMonitor{redis: rdb, now: time.Now}
}

// Reads classifies authenticated GETs, including new list and snapshot routes.
func (m *ReadVolumeMonitor) Reads(next http.Handler) http.Handler {
	if m == nil {
		return next
	}
	bulkRead := m.BulkRead(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			bulkRead.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// BulkRead applies the read class to an endpoint whose method is not GET.
func (m *ReadVolumeMonitor) BulkRead(next http.Handler) http.Handler {
	if m == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, authenticated := PrincipalFromContext(r.Context())
		if !authenticated || principal.UserID == "" {
			next.ServeHTTP(w, r)
			return
		}
		written := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(written, r)
		if written.Status() >= 200 && written.Status() < 300 && written.BytesWritten() > 0 {
			user := principal.UserID
			if principal.CredentialType == CredentialTaskToken {
				_, user = requestClass(r)
			}
			if user != "" {
				m.record(r.Context(), user, principal.CredentialType, written.BytesWritten())
			}
		}
	})
}

// One hash per user holds the current window and an exponentially weighted
// average of completed active windows that did not alert. The absolute byte
// threshold applies before a baseline exists. Lua deduplicates across replicas.
var recordReadVolume = redis.NewScript(`
local key = KEYS[1]
local slot, bytes, ttl, floor, min_reads, multiple, ceiling = unpack(ARGV)
slot = tonumber(slot)
local previous = redis.call('HMGET', key, 'slot', 'bytes', 'alerted', 'baseline')
local baseline = tonumber(previous[4]) or 0
local alerted = previous[3] == '1'
if not previous[1] or slot > tonumber(previous[1]) then
    if previous[2] and not alerted then
        local last = tonumber(previous[2])
        if baseline == 0 then
            baseline = last
        else
            baseline = math.floor((7 * baseline + last) / 8)
        end
    end
    alerted = false
    redis.call('HSET', key, 'slot', slot, 'bytes', 0, 'reads', 0, 'alerted', 0, 'baseline', baseline)
end
local total = redis.call('HINCRBY', key, 'bytes', bytes)
local reads = redis.call('HINCRBY', key, 'reads', 1)
redis.call('EXPIRE', key, ttl)
local relative_spike = baseline > 0 and reads >= tonumber(min_reads)
    and total >= tonumber(floor) and total > baseline * tonumber(multiple)
if alerted or (total < tonumber(ceiling) and not relative_spike) then
    return {}
end
redis.call('HSET', key, 'alerted', 1)
return {total, reads, baseline}
`)

func (m *ReadVolumeMonitor) record(ctx context.Context, user string, credential CredentialType, bytes int) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readVolumeTimeout)
	defer cancel()

	slot := m.now().Unix() / int64(readVolumeWindow/time.Second)
	alert, err := recordReadVolume.Run(ctx, m.redis, []string{"mul:api:read-volume:" + user},
		slot, bytes, int64(readVolumeTTL/time.Second), readVolumeMinBytes, readVolumeMinReads, readVolumeBaselineMultiple, readVolumeAbsoluteBytes).Int64Slice()
	if err != nil || len(alert) == 0 {
		return
	}
	slog.WarnContext(ctx, "security: anomalous read volume",
		"user_id", user, "credential_type", string(credential), "read_bytes", alert[0],
		"read_responses", alert[1], "baseline_bytes", alert[2], "window_seconds", int64(readVolumeWindow/time.Second))
}
