package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/multica-ai/multica/server/internal/util"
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
	redis  redis.UniversalClient
	now    func() time.Time
	notify func(context.Context, ReadVolumeAlert)
}

// ReadVolumeAlert is the workspace-scoped part of an anomalous read window.
// Bytes excludes traffic in other workspaces and requests without a workspace.
type ReadVolumeAlert struct {
	WorkspaceID   string            `json:"-"`
	UserID        string            `json:"-"`
	Credential    CredentialType    `json:"sign_in"`
	Bytes         int64             `json:"bytes"`
	Reads         int64             `json:"reads"`
	Rule          string            `json:"rule"`
	WindowStart   time.Time         `json:"window_start"`
	AlertTime     time.Time         `json:"alert_time"`
	Routes        []ReadVolumeRoute `json:"routes,omitempty"`
	TokenName     string            `json:"token_name,omitempty"`
	Client        string            `json:"client,omitempty"`
	ClientVersion string            `json:"client_version,omitempty"`
	TaskID        string            `json:"task_id,omitempty"`
}

type ReadVolumeRoute struct {
	Template string `json:"template"`
	Bytes    int64  `json:"bytes"`
	Reads    int64  `json:"reads"`
}

type readVolumeWorkspaceKey struct{}

func NewReadVolumeMonitor(rdb redis.UniversalClient, notify func(context.Context, ReadVolumeAlert)) *ReadVolumeMonitor {
	if rdb == nil {
		return nil
	}
	return &ReadVolumeMonitor{redis: rdb, now: time.Now, notify: notify}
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
		if m.notify != nil {
			// The workspace middleware is usually inside this wrapper. Capture
			// its verified scope without interpreting client-supplied selectors.
			var workspace string
			if member, ok := MemberFromContext(r.Context()); ok {
				workspace = util.UUIDToString(member.WorkspaceID)
			}
			r = r.WithContext(context.WithValue(r.Context(), readVolumeWorkspaceKey{}, &workspace))
		}
		next.ServeHTTP(written, r)
		if written.Status() >= 200 && written.Status() < 300 && written.BytesWritten() > 0 {
			user := principal.UserID
			if principal.CredentialType == CredentialTaskToken {
				_, user = requestClass(r)
			}
			if user != "" {
				m.record(r.Context(), user, principal.CredentialType, written.BytesWritten(), m.readVolumeRoute(r))
			}
		}
	})
}

// readVolumeRoute reads the registered Chi template after the handler runs.
func (m *ReadVolumeMonitor) readVolumeRoute(r *http.Request) string {
	routing := chi.RouteContext(r.Context())
	if routing == nil || m.notify == nil {
		return ""
	}
	route := routing.RoutePattern()
	if route == "" || len(route) > 256 || strings.ContainsAny(route, "?#") {
		return ""
	}
	return r.Method + " " + route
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
local workspace_bytes, workspace_reads = 0, 0
local workspace = KEYS[2]
local route = ARGV[8]
if workspace then
    local counted = redis.pcall('HINCRBY', workspace, 'bytes', bytes)
    if type(counted) == 'number' then
        workspace_bytes = counted
        workspace_reads = redis.call('HINCRBY', workspace, 'reads', 1)
        if workspace_reads == 1 then
            redis.call('EXPIRE', workspace, 600)
        end
        -- At most 256 server-registered templates per workspace/window.
        if route ~= '' and (redis.call('HEXISTS', workspace, route) == 1
            or redis.call('HLEN', workspace) < 514) then
            redis.call('HINCRBY', workspace, route, bytes)
            redis.call('HINCRBY', workspace, ':' .. route, 1)
        end
    end
end
local relative_spike = baseline > 0 and reads >= tonumber(min_reads)
    and total >= tonumber(floor) and total > baseline * tonumber(multiple)
if alerted or (total < tonumber(ceiling) and not relative_spike) then
    return {}
end
redis.call('HSET', key, 'alerted', 1)
local rule = total >= tonumber(ceiling) and 'hard_limit' or 'sudden_spike'
local result = {total, reads, baseline, workspace_bytes, workspace_reads, rule}
if workspace_bytes > 0 then
    local fields = redis.call('HGETALL', workspace)
    local routes = {}
    for i = 1, #fields, 2 do
        local template = fields[i]
        if template ~= 'bytes' and template ~= 'reads' and string.sub(template, 1, 1) ~= ':' then
            routes[#routes+1] = {template, tonumber(fields[i+1])}
        end
    end
    table.sort(routes, function(a, b)
        if a[2] == b[2] then return a[1] < b[1] end
        return a[2] > b[2]
    end)
    for i = 1, math.min(#routes, 5) do
        result[#result+1] = routes[i][1]
        result[#result+1] = routes[i][2]
        result[#result+1] = tonumber(redis.call('HGET', workspace, ':' .. routes[i][1]))
    end
end
return result
`)

func (m *ReadVolumeMonitor) record(ctx context.Context, user string, credential CredentialType, bytes int, route string) {
	now := m.now().UTC()
	slot := now.Unix() / int64(readVolumeWindow/time.Second)
	key := "mul:api:read-volume:" + user
	keys := []string{key}
	workspace, _ := ctx.Value(readVolumeWorkspaceKey{}).(*string)
	if workspace != nil && *workspace != "" {
		// The tag is the complete existing key, so both keys share its Redis
		// Cluster slot. The short-lived counter belongs to just this window.
		keys = append(keys, "{"+key+"}:"+strconv.FormatInt(slot, 10)+":"+*workspace+":report")
	}
	redisCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readVolumeTimeout)
	alert, err := recordReadVolume.Run(redisCtx, m.redis, keys,
		slot, bytes, int64(readVolumeTTL/time.Second), readVolumeMinBytes, readVolumeMinReads, readVolumeBaselineMultiple, readVolumeAbsoluteBytes, route).Slice()
	cancel()
	if err != nil || len(alert) == 0 {
		return
	}
	slog.WarnContext(ctx, "security: anomalous read volume",
		"user_id", user, "credential_type", string(credential), "read_bytes", alert[0],
		"read_responses", alert[1], "baseline_bytes", alert[2], "window_seconds", int64(readVolumeWindow/time.Second))
	if len(keys) != 2 || alert[3].(int64) <= 0 {
		return
	}
	report := ReadVolumeAlert{
		WorkspaceID: *workspace, UserID: user, Credential: credential,
		Bytes: alert[3].(int64), Reads: alert[4].(int64), Rule: alert[5].(string),
		WindowStart: time.Unix(slot*int64(readVolumeWindow/time.Second), 0).UTC(), AlertTime: now,
	}
	for i := 6; i < len(alert); i += 3 {
		report.Routes = append(report.Routes, ReadVolumeRoute{Template: alert[i].(string), Bytes: alert[i+1].(int64), Reads: alert[i+2].(int64)})
	}
	report.setRequestDetails(ctx)
	m.notify(context.WithoutCancel(ctx), report)
}

var readVolumeClientVersion = regexp.MustCompile(`^[vV]?[0-9]{1,6}(\.[0-9]{1,6}){1,3}(-[A-Za-z0-9][A-Za-z0-9.-]{0,23})?$`)

func (a *ReadVolumeAlert) setRequestDetails(ctx context.Context) {
	principal, _ := PrincipalFromContext(ctx)
	pat, _ := PersonalAccessTokenFromContext(ctx)
	if a.Credential == CredentialPAT {
		a.TokenName = pat.TokenName
	}
	if a.Credential == CredentialTaskToken {
		a.TaskID = principal.TaskID
	}
	platform, version, _ := ClientMetadataFromContext(ctx)
	switch platform {
	case "web", "desktop", "cli", "daemon", "mobile", "ios", "android":
		a.Client = platform
		if readVolumeClientVersion.MatchString(version) {
			a.ClientVersion = version
		}
	default:
		if label := MCPClientLabelFromContext(ctx); label != "" {
			a.Client = label
		} else if a.Credential == CredentialSessionCookie {
			a.Client = "web"
		} else if principal.Client == "cli_code" {
			a.Client = "cli"
		}
	}
}
