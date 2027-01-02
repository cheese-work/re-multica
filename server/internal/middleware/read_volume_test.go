package middleware

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func captureReadVolumeLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	logs := new(bytes.Buffer)
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(logger) })
	return logs
}

func TestReadVolumeAlertsOnceAcrossCredentials(t *testing.T) {
	fixture := newAPIRateLimitFixture(t)
	monitor := NewReadVolumeMonitor(fixture.rdb, nil)
	now := time.Unix(600, 0)
	monitor.now = func() time.Time { return now }
	logs := captureReadVolumeLogs(t)

	send := func(method, path, user string, kind CredentialType, size int, status int) {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-User-ID", user)
		if kind == CredentialTaskToken {
			req.Header.Set("X-Actor-Source", "task_token")
		}
		req = req.WithContext(WithPrincipal(req.Context(), Principal{UserID: user, CredentialType: kind}))
		rec := httptest.NewRecorder()
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write(make([]byte, size))
		})
		if method == http.MethodPost {
			monitor.BulkRead(handler).ServeHTTP(rec, req)
		} else {
			monitor.Reads(handler).ServeHTTP(rec, req)
		}
		if rec.Code != status || rec.Body.Len() != size {
			t.Fatalf("%s %s response = %d, %d bytes; want %d, %d bytes", method, path, rec.Code, rec.Body.Len(), status, size)
		}
	}

	const line = "security: anomalous read volume"
	const fixtureResponse = 1 << 20
	// A few index pages and small repeated task/CI reads establish normal use.
	for range 3 {
		send(http.MethodGet, "/api/search-index/snapshot", fixture.alice, CredentialSessionCookie, fixtureResponse, http.StatusOK)
	}
	for range 24 {
		send(http.MethodGet, "/api/issues", fixture.alice, CredentialTaskToken, 1024, http.StatusOK)
		send(http.MethodGet, "/api/issues", fixture.bob, CredentialPAT, 1024, http.StatusOK)
	}
	now = now.Add(readVolumeWindow)
	for range 3 {
		send(http.MethodGet, "/api/search-index/snapshot", fixture.alice, CredentialSessionCookie, fixtureResponse, http.StatusOK)
	}
	for range 12 {
		send(http.MethodPost, "/api/squads/test/export", fixture.alice, CredentialSessionCookie, fixtureResponse, http.StatusForbidden)
	}
	if strings.Contains(logs.String(), line) {
		t.Fatalf("ordinary reads and denied responses alerted: %s", logs)
	}

	// Cross the personal baseline with multiple credential types and surfaces.
	for range 10 {
		send(http.MethodGet, "/api/issues", fixture.alice, CredentialSessionBearer, fixtureResponse, http.StatusOK)
		send(http.MethodPost, "/api/squads/test/export", fixture.alice, CredentialPAT, fixtureResponse, http.StatusOK)
	}
	if strings.Contains(logs.String(), line) {
		t.Fatal("alert fired below eight times the personal baseline")
	}
	for range 4 {
		send(http.MethodGet, "/api/issues", fixture.alice, CredentialMCPOAuth, fixtureResponse, http.StatusOK)
	}
	got := logs.String()
	for _, want := range []string{
		`"user_id":"` + fixture.alice + `"`, `"credential_type":"mcp_oauth"`,
		`"read_bytes":` + strconv.Itoa(25*fixtureResponse),
		`"baseline_bytes":` + strconv.Itoa(3*fixtureResponse+24*1024),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expected alert field %s in %s", want, got)
		}
	}
	if strings.Count(got, line) != 1 {
		t.Fatalf("expected exactly one warning; got %s", got)
	}

	// The spike is excluded from the rolling baseline.
	now = now.Add(readVolumeWindow)
	send(http.MethodGet, "/api/issues", fixture.alice, CredentialPAT, 1024, http.StatusOK)
	key := "mul:api:read-volume:" + fixture.alice
	if baseline, err := fixture.rdb.HGet(t.Context(), key, "baseline").Int(); err != nil || baseline != 3*fixtureResponse+24*1024 {
		t.Fatalf("baseline after spike = %d, error = %v", baseline, err)
	}

	if err := fixture.rdb.Close(); err != nil {
		t.Fatal(err)
	}
	send(http.MethodGet, "/api/issues", fixture.alice, CredentialPAT, 1024, http.StatusOK)
}

func TestReadVolumeLogsWhenWorkspaceCounterFails(t *testing.T) {
	fixture := newAPIRateLimitFixture(t)
	monitor := NewReadVolumeMonitor(fixture.rdb, func(context.Context, ReadVolumeAlert) {
		t.Error("workspace notice delivered without a workspace byte count")
	})
	monitor.now = func() time.Time { return time.Unix(600, 0) }
	logs := captureReadVolumeLogs(t)
	key := "mul:api:read-volume:" + fixture.alice
	workspace := "workspace"
	workspaceKey := "{" + key + "}:2:" + workspace + ":report"
	if err := fixture.rdb.LPush(t.Context(), workspaceKey, "wrong type").Err(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fixture.rdb.Del(context.Background(), workspaceKey, key).Err() })
	ctx := context.WithValue(t.Context(), readVolumeWorkspaceKey{}, &workspace)
	monitor.record(ctx, fixture.alice, CredentialPAT, readVolumeAbsoluteBytes, "")
	if !strings.Contains(logs.String(), "security: anomalous read volume") {
		t.Fatal("workspace counter failure suppressed the original warning")
	}
}

func TestReadVolumeBackToBackWindowsDeduplicateAcrossMonitors(t *testing.T) {
	rdb := newRedisTestClient(t)
	now := time.Unix(600, 0)
	first, second := NewReadVolumeMonitor(rdb, nil), NewReadVolumeMonitor(rdb, nil)
	first.now = func() time.Time { return now }
	second.now = first.now

	logs := captureReadVolumeLogs(t)

	first.record(t.Context(), "test-user", CredentialPAT, 1024, "")
	now = now.Add(readVolumeWindow)

	for range 2 {
		for range readVolumeMinReads {
			first.record(context.Background(), "test-user", CredentialPAT, readVolumeMinBytes, "")
			second.record(context.Background(), "test-user", CredentialPAT, readVolumeMinBytes, "")
		}
		now = now.Add(readVolumeWindow)
	}
	if got := strings.Count(logs.String(), "security: anomalous read volume"); got != 2 {
		t.Fatalf("got %d alerts, want one per window across monitors: %s", got, logs)
	}
}

func TestReadVolumeAlertsWithoutBaselineAndExcludesSpikes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		expired bool
	}{
		{"new account", false},
		{"expired account state", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rdb := newRedisTestClient(t)
			monitor := NewReadVolumeMonitor(rdb, nil)
			now := time.Unix(600, 0)
			monitor.now = func() time.Time { return now }
			logs := captureReadVolumeLogs(t)
			const user = "test-user"
			const key = "mul:api:read-volume:" + user
			if tc.expired {
				monitor.record(t.Context(), user, CredentialPAT, 1024, "")
				if expired, err := rdb.ExpireAt(t.Context(), key, time.Unix(1, 0)).Result(); err != nil || !expired {
					t.Fatalf("expire existing user state: expired = %t, error = %v", expired, err)
				}
				now = now.Add(readVolumeTTL)
			}

			for window := range 2 {
				for range 1000 {
					monitor.record(t.Context(), user, CredentialPAT, 1<<20, "")
				}
				if got := strings.Count(logs.String(), "security: anomalous read volume"); got != 1 {
					t.Errorf("window %d: got %d alerts, want one: %s", window+1, got, logs)
				}
				if baseline, err := rdb.HGet(t.Context(), key, "baseline").Int(); err != nil || baseline != 0 {
					t.Errorf("window %d: baseline = %d, want zero, error = %v", window+1, baseline, err)
				}
				logs.Reset()
				now = now.Add(readVolumeWindow)
			}
		})
	}
}

func TestReadVolumeAlertsAtAbsoluteThresholdBeforeMinimumReads(t *testing.T) {
	rdb := newRedisTestClient(t)
	monitor := NewReadVolumeMonitor(rdb, nil)
	now := time.Unix(600, 0)
	monitor.now = func() time.Time { return now }
	logs := captureReadVolumeLogs(t)
	const user = "test-user"
	const line = "security: anomalous read volume"

	monitor.record(t.Context(), user, CredentialPAT, 1024, "")
	now = now.Add(readVolumeWindow)
	for range 9 {
		monitor.record(t.Context(), user, CredentialPAT, 20<<20, "")
	}
	if strings.Contains(logs.String(), line) {
		t.Fatalf("180 MiB in nine responses alerted: %s", logs)
	}
	for range 2 {
		monitor.record(t.Context(), user, CredentialPAT, 20<<20, "")
	}
	if got := strings.Count(logs.String(), line); got != 1 || !strings.Contains(logs.String(), `"read_responses":10`) {
		t.Fatalf("expected one alert on response 10 when the window reaches 200 MiB: %s", logs)
	}
}

func TestReadVolumeWorkspaceReport(t *testing.T) {
	rdb := newRedisTestClient(t)
	var got ReadVolumeAlert
	monitor := NewReadVolumeMonitor(rdb, func(_ context.Context, alert ReadVolumeAlert) { got = alert })
	monitor.now = func() time.Time { return time.Unix(607, 0) }
	record := func(workspace, route string, size int) {
		t.Helper()
		ctx := context.WithValue(t.Context(), readVolumeWorkspaceKey{}, &workspace)
		monitor.record(ctx, "reader", CredentialPAT, size, route)
	}
	record("other-workspace", "/api/other", 10<<20)
	for range 2 {
		record("workspace", "/api/issues/{id}", 5<<20)
	}
	record("workspace", "/api/issues", 180<<20)
	if got.WorkspaceID != "workspace" || got.Bytes != 190<<20 || got.Reads != 3 || got.Rule != "hard_limit" ||
		got.WindowStart.Unix() != 600 || got.AlertTime.Unix() != 607 {
		t.Fatalf("wrong workspace totals or trigger: %+v", got)
	}
	if len(got.Routes) != 2 || got.Routes[0].Template != "/api/issues" || got.Routes[0].Bytes != 180<<20 ||
		got.Routes[1].Template != "/api/issues/{id}" || got.Routes[1].Bytes != 10<<20 {
		t.Fatalf("wrong routes: %+v", got.Routes)
	}
}
