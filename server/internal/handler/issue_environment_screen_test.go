package handler

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

type screenNotifier func(runtime, hint string)

func (f screenNotifier) NotifyPendingWork(runtime, hint string) { f(runtime, hint) }

func TestIssueEnvironmentScreenAuthorizationAndRelay(t *testing.T) {
	t.Run("single API replica", func(t *testing.T) {
		testIssueEnvironmentScreen(t, &EnvironmentScreens{}, nil)
	})
	t.Run("separate API replicas through Redis", func(t *testing.T) {
		url := os.Getenv("REDIS_TEST_URL")
		if url == "" {
			t.Skip("requires REDIS_TEST_URL")
		}
		opts, err := redis.ParseURL(url)
		if err != nil {
			t.Fatal(err)
		}
		client := redis.NewClient(opts)
		defer client.Close()
		testIssueEnvironmentScreen(t, &EnvironmentScreens{Redis: client}, &EnvironmentScreens{Redis: client})
	})
}

func testIssueEnvironmentScreen(t *testing.T, viewer, reporter *EnvironmentScreens) {
	issueID, taskID := issueEnvironmentFixture(t)
	reportEnvironments(t, taskID, map[string]any{
		"key": "detected:device", "kind": protocol.EnvironmentKindAndroidScreen,
		"source": "detected", "name": "Pixel", "state": "running",
	}).Want(http.StatusOK)
	env := listEnvironments(t, issueID)["Pixel"]
	if env.RuntimeID == nil {
		t.Fatal("no runtime on screen environment")
	}
	h := &Handler{Queries: testHandler.Queries, EnvironmentScreens: viewer}
	if reporter == nil {
		reporter = viewer
	}
	reportHandler := &Handler{Queries: testHandler.Queries, EnvironmentScreens: reporter}
	frame := []byte("\x89PNG\r\n\x1a\nfixture")
	calls := 0
	h.DaemonPendingWork = screenNotifier(func(runtime, hint string) {
		calls++
		fields := strings.Split(hint, "/")
		if len(fields) != 6 || fields[2] != issueID || fields[3] != taskID || fields[4] != env.LocalKey || runtime != *env.RuntimeID {
			t.Fatalf("bad screen target: %s %s", runtime, hint)
		}
		budget, err := strconv.ParseInt(fields[5], 10, 64)
		if err != nil || budget <= 0 || budget > protocol.ScreenRequestTimeout.Milliseconds() {
			t.Fatalf("invalid remaining budget %q", fields[5])
		}
		req := newOwnerDaemonRequest(http.MethodPost, "/", frame)
		req = withURLParams(req, "runtimeId", runtime, "requestId", fields[1])
		w := httptest.NewRecorder()
		reportHandler.ReportEnvironmentScreen(w, req)
		if w.Code != http.StatusNoContent {
			t.Fatalf("report screen status %d: %s", w.Code, w.Body.String())
		}
	})
	get := func(req *http.Request, issue string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.IssueEnvironmentScreen(w, withURLParams(req, "id", issue, "environmentId", env.ID))
		return w
	}
	if w := get(httptest.NewRequest(http.MethodGet, "/", nil), issueID); w.Code != http.StatusUnauthorized || calls != 0 {
		t.Fatalf("anonymous screen status = %d, wakeups = %d", w.Code, calls)
	}
	project := dbfx.Project(t, "Private screen project", testutil.Cols{"visibility": "private"})
	dbfx.Exec(t, "UPDATE issue SET project_id = $1 WHERE id = $2", project, issueID)
	reader := dbfx.User(t, "Outside screen reader", randomID()+"@example.test")
	dbfx.Member(t, testWorkspaceID, reader, "member")
	if w := get(newRequestAs(reader, http.MethodGet, "/", nil), issueID); w.Code != http.StatusNotFound || calls != 0 {
		t.Fatalf("outside member screen status = %d, wakeups = %d", w.Code, calls)
	}
	dbfx.Exec(t, "UPDATE issue SET project_id = NULL WHERE id = $1", issueID)
	other := dbfx.Issue(t, "other screen issue")
	if w := get(newRequest(http.MethodGet, "/", nil), other); w.Code != http.StatusNotFound || calls != 0 {
		t.Fatalf("cross-issue screen status = %d, wakeups = %d", w.Code, calls)
	}
	w := get(newRequest(http.MethodGet, "/", nil), issueID)
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), frame) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("screen status = %d, body = %q, headers = %v", w.Code, w.Body.Bytes(), w.Header())
	}
	dbfx.Exec(t, "UPDATE agent_task_queue SET status = 'completed' WHERE id = $1", taskID)
	dbfx.Exec(t, "UPDATE issue_environment SET state = 'exited', ended_at = now() WHERE id = $1", env.ID)
	if w := get(newRequest(http.MethodGet, "/", nil), issueID); w.Code != http.StatusGone || calls != 1 {
		t.Fatalf("ended screen status = %d, wakeups = %d", w.Code, calls)
	}
}
