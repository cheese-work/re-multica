package connectedapps

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// A Connector is a read-only data app Multica serves itself: named queries
// against one service, read with a credential from the server's configuration.
// It appears in Apps like a remote MCP app, and a workspace admin connects it
// as the team account. It serves only the workspace it is configured for,
// because the credential reads that whole service.
type Connector struct {
	Slug, Name, Category string
	WorkspaceID          string
	BaseURL              string
	client               *http.Client
	RunReadable          bool
	stopState            func(context.Context, pgtype.UUID) (db.GetWorkspaceStopRow, error)
	// Header carries Secret on every request.
	Header, Secret string
	Queries        []Query
}

// ConnectorsFromEnv is every connector this server is configured for. A new
// connector is added here, which puts it under the contract test.
func ConnectorsFromEnv(getenv func(string) string) []Connector {
	var out []Connector
	for _, build := range connectorBuilders {
		if c, ok := build(getenv); ok {
			out = append(out, c)
		}
	}
	return out
}

var errConnectorStopped = errors.New("connector reads are stopped in this workspace")

var connectorBuilders = []func(func(string) string) (Connector, bool){Sub2APIConnector, firebaseConnector, googleSheetsConnector}

// ServesWorkspace is false for a connector configured for another workspace.
func (a RemoteApp) ServesWorkspace(workspaceID string) bool {
	return a.connector == nil || a.connector.WorkspaceID == workspaceID
}

// CanLinkProject reports whether project runs can use this connector.
func (a RemoteApp) CanLinkProject() bool { return a.connector != nil && a.connector.RunReadable }

// TeamOnly reports an app that has no personal account.
func (a RemoteApp) TeamOnly() bool { return a.connector != nil || a.guard != nil }

// ServerConfigured reports a read-only connector that uses a server-side key.
func (a RemoteApp) ServerConfigured() bool { return a.connector != nil }

type ConnectorConnectError string

const (
	ConnectorKeyRejected ConnectorConnectError = "connector_key_rejected"
	ConnectorReadFailed  ConnectorConnectError = "connector_read_failed"
)

func (e ConnectorConnectError) Error() string { return string(e) }

func (c *Connector) verifyRead(ctx context.Context, now time.Time) error {
	if len(c.Queries) == 0 {
		return ConnectorReadFailed
	}
	ctx, cancel := context.WithTimeout(ctx, connectorHTTP.Timeout)
	defer cancel()
	ctx, reject := context.WithCancelCause(ctx)
	defer reject(nil)
	// During Connect, an authorization failure is fatal even when the
	// query normally treats one unreadable account as missing data.
	get := func(ctx context.Context, path string, query url.Values, out any) error {
		err := c.get(ctx, path, query, out)
		if errors.Is(err, ConnectorKeyRejected) {
			reject(ConnectorKeyRejected)
		}
		return err
	}
	for _, q := range c.Queries {
		_, err := c.runWithGet(ctx, q, now, get)
		if errors.Is(err, ConnectorKeyRejected) || errors.Is(context.Cause(ctx), ConnectorKeyRejected) {
			return ConnectorKeyRejected
		}
		if err != nil {
			return ConnectorReadFailed
		}
	}
	return nil
}

// Query is one entry of a connector's manifest. Fields is its output schema:
// a result with any other field, type or a missing field is refused.
type Query struct {
	Name, Description string
	// Freshness is how old a value may be before the query reports it as null.
	Freshness time.Duration
	Fields    []Field
	Run       func(ctx context.Context, get Get, now time.Time) ([]Row, error)
	// Points turns a row into daily metric_point values; nil stores nothing.
	Points            func(row Row, now time.Time) []Point
	inputPatterns     map[string]*regexp.Regexp
	requiredWithInput string
	runWithInput      func(context.Context, Get, time.Time, map[string]string) ([]Row, error)
}

// Field is one output column. Type is "string", "number" or "boolean".
type Field struct {
	Name, Type string
	Nullable   bool
}

// Row is one result row.
type Row = map[string]any

// Point is one daily value; a nil Value means "no data".
type Point struct {
	Metric, ScopeType, ScopeID string
	Day                        time.Time
	Value                      *float64
}

// Get reads JSON from the connector's service. It is the only access a query
// has, and it can only send GET.
type Get func(ctx context.Context, path string, query url.Values, out any) error

const (
	connectorEndpoint       = "connector:"
	connectorMaxBody        = 8 << 20
	connectorMetricsEvery   = 15 * time.Minute
	connectorMetricsTimeout = 2 * time.Minute
)

// ictZone is the day boundary of metric_point.
var ictZone = time.FixedZone("ICT", 7*60*60)

var connectorHTTP = &http.Client{
	Timeout: 10 * time.Second,
	// A redirect would carry the credential to wherever it points.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var credentialShape = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}|\badmin-[0-9a-f]{32,}|Bearer [A-Za-z0-9._-]{16,}|\bya29\.[A-Za-z0-9_-]+|\beyJ[A-Za-z0-9_-]{16,}\.`)

// get reports errors without the URL or the transport's message: both reach
// agents and logs.
func (c *Connector) get(ctx context.Context, path string, query url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+path+"?"+query.Encode(), nil)
	if err != nil {
		return errors.New("connector: invalid request")
	}
	if c.Header != "" {
		req.Header.Set(c.Header, c.Secret)
	}
	res, err := cmp.Or(c.client, connectorHTTP).Do(req)
	if err != nil {
		return fmt.Errorf("%s: request failed", c.Slug)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		return ConnectorKeyRejected
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: request failed with status %d", c.Slug, res.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(res.Body, connectorMaxBody)).Decode(out) != nil {
		return fmt.Errorf("%s: unreadable response", c.Slug)
	}
	return nil
}

// run executes a query and refuses a result that breaks its schema or carries
// a credential.
func (c *Connector) run(ctx context.Context, q Query, now time.Time) ([]Row, error) {
	return c.runWithGet(ctx, q, now, c.get)
}

func (c *Connector) runWithGet(ctx context.Context, q Query, now time.Time, get Get) ([]Row, error) {
	if c.stopState != nil {
		workspaceID, _ := util.ParseUUID(c.WorkspaceID)
		switch state, err := c.stopState(ctx, workspaceID); {
		case err != nil:
			return nil, errors.New("connector workspace is unavailable")
		case state.Stopped:
			return nil, errConnectorStopped
		}
	}
	rows, err := q.Run(ctx, get, now)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if len(row) != len(q.Fields) {
			return nil, fmt.Errorf("%s: %s result does not match its schema", c.Slug, q.Name)
		}
		for _, f := range q.Fields {
			v, ok := row[f.Name]
			if !ok || !fieldAccepts(f, v) {
				return nil, fmt.Errorf("%s: %s field %q does not match its schema", c.Slug, q.Name, f.Name)
			}
		}
	}
	raw, err := json.Marshal(rows)
	if err != nil || (c.Secret != "" && strings.Contains(string(raw), c.Secret)) || credentialShape.Match(raw) {
		return nil, fmt.Errorf("%s: %s result refused: it contains a credential", c.Slug, q.Name)
	}
	return rows, nil
}

func fieldAccepts(f Field, v any) bool {
	switch v := v.(type) {
	case nil:
		return f.Nullable
	case string:
		return f.Type == "string"
	case bool:
		return f.Type == "boolean"
	case int64:
		return f.Type == "number"
	case float64:
		return f.Type == "number" && !math.IsNaN(v) && !math.IsInf(v, 0)
	}
	return false
}

// tools is the connector's MCP tool list.
func (c *Connector) tools() []json.RawMessage {
	out := make([]json.RawMessage, 0, len(c.Queries))
	for _, q := range c.Queries {
		props, required := map[string]any{}, []string{}
		for _, f := range q.Fields {
			kind := any(f.Type)
			if f.Nullable {
				kind = []string{f.Type, "null"}
			}
			props[f.Name] = map[string]any{"type": kind}
			required = append(required, f.Name)
		}
		inputProperties := map[string]any{}
		for name, pattern := range q.inputPatterns {
			inputProperties[name] = map[string]any{"type": "string", "pattern": pattern.String()}
		}
		inputSchema := map[string]any{"type": "object", "properties": inputProperties, "additionalProperties": false}
		if q.requiredWithInput != "" {
			inputSchema["if"] = map[string]any{"minProperties": 1}
			inputSchema["then"] = map[string]any{"required": []string{q.requiredWithInput}}
		}
		description := q.Description
		if q.Freshness > 0 {
			description += fmt.Sprintf(" A null value means no data, not zero; values older than %s are null.", q.Freshness)
		}
		raw, _ := json.Marshal(map[string]any{
			"name":        q.Name,
			"description": description,
			"inputSchema": inputSchema,
			"outputSchema": map[string]any{"type": "object", "required": []string{"fetched_at", "rows"}, "properties": map[string]any{
				"fetched_at": map[string]any{"type": "string"},
				"rows": map[string]any{"type": "array", "items": map[string]any{
					"type": "object", "properties": props, "required": required, "additionalProperties": false,
				}},
			}},
			"annotations": map[string]any{"readOnlyHint": true},
		})
		out = append(out, raw)
	}
	return out
}

// connectorUpstream answers for connectors in process and leaves every other
// app to the network.
type connectorUpstream struct {
	RemoteUpstream
	connectors map[string]*Connector // by RemoteApp.Endpoint
	now        func() time.Time
}

func (u connectorUpstream) ListTools(ctx context.Context, endpoint, token string) ([]json.RawMessage, error) {
	if c, ok := u.connectors[endpoint]; ok {
		return c.tools(), nil
	}
	return u.RemoteUpstream.ListTools(ctx, endpoint, token)
}

func (u connectorUpstream) CallTool(ctx context.Context, endpoint, token, name string, args map[string]any) (json.RawMessage, error) {
	c, ok := u.connectors[endpoint]
	if !ok {
		return u.RemoteUpstream.CallTool(ctx, endpoint, token, name, args)
	}
	for _, q := range c.Queries {
		if q.Name != name {
			continue
		}
		if q.runWithInput != nil && len(args) > 0 {
			input := make(map[string]string, len(args))
			for name, arg := range args {
				pattern, allowed := q.inputPatterns[name]
				value, ok := arg.(string)
				if !allowed || !ok || !pattern.MatchString(value) {
					return nil, errors.New("invalid connector query arguments")
				}
				input[name] = value
			}
			if q.requiredWithInput != "" && input[q.requiredWithInput] == "" {
				return nil, fmt.Errorf("missing %s", q.requiredWithInput)
			}
			run := q.runWithInput
			q.Run = func(ctx context.Context, get Get, now time.Time) ([]Row, error) {
				return run(ctx, get, now, input)
			}
		}
		now := u.now()
		rows, err := c.run(ctx, q, now)
		if err != nil {
			return nil, err
		}
		data := map[string]any{"fetched_at": now.UTC().Format(time.RFC3339), "rows": rows}
		result := jsonResult(data)
		result["structuredContent"] = data
		return json.Marshal(result)
	}
	return nil, fmt.Errorf("%s has no query %q", c.Slug, name)
}

func (s *Service) runConnectorMetrics(ctx context.Context) {
	t := time.NewTicker(connectorMetricsEvery)
	defer t.Stop()
	for {
		s.CollectConnectorMetrics(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// TeamConnected reports whether a catalog app has a usable workspace connection.
func (s *Service) TeamConnected(ctx context.Context, workspace pgtype.UUID, slug string) bool {
	if !s.Catalog(ctx, workspace).Allows(slug) {
		return false
	}
	_, err := s.resolveRemoteAccount(ctx, workspace, pgtype.UUID{}, slug, ScopeTeam)
	return err == nil
}

// AccountQuota reads the Sub2API account quota for the burn governor. ok is
// false when no connected team account asks for it.
func (s *Service) AccountQuota(ctx context.Context) (pgtype.UUID, []Row, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, connectorMetricsTimeout)
	defer cancel()
	for _, app := range s.RemoteApps() {
		c := app.connector
		if c == nil || c.Slug != "sub2api" {
			continue
		}
		workspace, err := util.ParseUUID(c.WorkspaceID)
		if err != nil {
			continue
		}
		acct, err := s.resolveRemoteAccount(ctx, workspace, pgtype.UUID{}, app.Slug, ScopeTeam)
		if err != nil {
			continue
		}
		for _, q := range c.Queries {
			if q.Name == "get_account_quota" {
				q.Run = sub2apiBurnQuota
				q.Fields = append(slices.Clone(q.Fields),
					Field{Name: "rejection_reason", Type: "string"},
					Field{Name: "last_used_at", Type: "string", Nullable: true},
				)
				rows, err := c.run(ctx, q, s.now())
				if err == nil {
					s.recordConnectorRead(ctx, acct)
				}
				return workspace, rows, true, err
			}
		}
	}
	return pgtype.UUID{}, nil, false, nil
}

// CollectConnectorMetrics stores what each connected connector reads today, so
// a page can show it without a run. When a read fails, today's stored values of
// that query become null rather than passing for current.
func (s *Service) CollectConnectorMetrics(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, connectorMetricsTimeout)
	defer cancel()
	for _, app := range s.RemoteApps() {
		c := app.connector
		if c == nil {
			continue
		}
		workspace, err := util.ParseUUID(c.WorkspaceID)
		if err != nil {
			continue
		}
		// No connected team account, no collection.
		acct, err := s.resolveRemoteAccount(ctx, workspace, pgtype.UUID{}, app.Slug, ScopeTeam)
		if err != nil {
			continue
		}
		for _, q := range c.Queries {
			if q.Points == nil {
				continue
			}
			if err := s.storePoints(ctx, c, q, workspace, acct); err != nil {
				slog.WarnContext(ctx, "connectedapps: collect connector metrics failed", "app", c.Slug, "query", q.Name, "error", err)
			}
		}
	}
}

func (s *Service) recordConnectorRead(ctx context.Context, acct account) {
	if err := s.q.RecordConnectorRead(ctx, db.RecordConnectorReadParams{
		ID: acct.connectionID, ConnectedAt: acct.connectedAt,
	}); err != nil {
		slog.WarnContext(ctx, "connectedapps: could not record successful connector read")
	}
}

func (s *Service) storePoints(ctx context.Context, c *Connector, q Query, workspace pgtype.UUID, acct account) error {
	now, source := s.now(), c.Slug+"."+q.Name
	rows, err := c.run(ctx, q, now)
	if errors.Is(err, errConnectorStopped) {
		return nil
	}
	if err != nil {
		today := pgtype.Date{Time: now.In(ictZone), Valid: true}
		return errors.Join(err, s.q.ClearMetricPoints(context.WithoutCancel(ctx), db.ClearMetricPointsParams{WorkspaceID: workspace, Source: source, At: today}))
	}
	s.recordConnectorRead(ctx, acct)
	for _, row := range rows {
		for _, p := range q.Points(row, now) {
			var value pgtype.Float8
			if p.Value != nil {
				value = pgtype.Float8{Float64: *p.Value, Valid: true}
			}
			if err := s.q.UpsertMetricPoint(ctx, db.UpsertMetricPointParams{
				WorkspaceID: workspace, Metric: p.Metric, ScopeType: p.ScopeType, ScopeID: p.ScopeID,
				At: pgtype.Date{Time: p.Day, Valid: true}, Value: value, Source: source,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}
